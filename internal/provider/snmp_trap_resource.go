package provider

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// snmpTrapTargetResource is one receiver of SNMP traps. The switch prints
// `snmp-server trap target-address <ip> <community> version <v> udp-port <p>`
// and adds a `snmp-server notify-filter <n> remote <ip>` line of its own,
// which goes away with the target.
type snmpTrapTargetResource struct{ client *cli.Client }

func newSNMPTrapTargetResource() resource.Resource { return &snmpTrapTargetResource{} }

var (
	_ resource.ResourceWithConfigure   = (*snmpTrapTargetResource)(nil)
	_ resource.ResourceWithImportState = (*snmpTrapTargetResource)(nil)
)

type snmpTrapTargetModel struct {
	Address   types.String `tfsdk:"address"`
	Community types.String `tfsdk:"community"`
	Version   types.String `tfsdk:"version"`
	UDPPort   types.Int64  `tfsdk:"udp_port"`
}

const trapTargetPrefix = "snmp-server trap target-address"

func (r *snmpTrapTargetResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snmp_trap_target"
}

func (r *snmpTrapTargetResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A host that SNMP traps are sent to (`snmp-server trap target-address`), SNMP v1 or v2c. " +
			"The switch prints the community in clear text. Import with the address.",
		Attributes: map[string]schema.Attribute{
			"address": schema.StringAttribute{
				Required:      true,
				Description:   "IPv4 address of the receiver.",
				Validators:    []validator.String{ipv4Validator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"community": schema.StringAttribute{
				Required:    true,
				Sensitive:   true,
				Description: "Community string sent with the traps, a single word.",
				Validators:  []validator.String{stringvalidator.RegexMatches(oneWordRE, "must be a single word")},
			},
			"version": schema.StringAttribute{
				Optional: true, Computed: true,
				Default:     stringdefault.StaticString("2c"),
				Description: "`1` or `2c` (the default here; the switch's own default is 1).",
				Validators:  []validator.String{stringvalidator.OneOf("1", "2c")},
			},
			"udp_port": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(162),
				Description: "UDP port of the receiver. Default 162.",
				Validators:  []validator.Int64{int64validator.Between(1, 65535)},
			},
		},
	}
}

func (r *snmpTrapTargetResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// read fills m from the switch; found is false if there is no such target.
func (r *snmpTrapTargetResource) read(ctx context.Context, m *snmpTrapTargetModel) (found bool, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range valuesOf(rc, trapTargetPrefix+" "+m.Address.ValueString()) {
		f := strings.Fields(v) // <community> version <v> udp-port <p>
		if len(f) != 5 || f[1] != "version" || f[3] != "udp-port" {
			continue
		}
		port, _ := strconv.ParseInt(f[4], 10, 64)
		m.Community, m.Version, m.UDPPort = types.StringValue(f[0]), types.StringValue(f[2]), types.Int64Value(port)
		return true, nil
	}
	return false, nil
}

func (r *snmpTrapTargetResource) set(ctx context.Context, m *snmpTrapTargetModel, replace bool) error {
	var cmds []string
	if replace {
		// Setting an address again was not tried; removing first is
		// known to work.
		cmds = append(cmds, "no "+trapTargetPrefix+" "+m.Address.ValueString())
	}
	cmds = append(cmds, fmt.Sprintf("%s %s %s version %s udp-port %d", trapTargetPrefix,
		m.Address.ValueString(), m.Community.ValueString(), m.Version.ValueString(), m.UDPPort.ValueInt64()))
	if err := r.client.Configure(ctx, nil, cmds); err != nil {
		return err
	}
	got := *m
	found, err := r.read(ctx, &got)
	if err != nil {
		return err
	}
	// Never put the community in a message of our own.
	if !found || !got.Community.Equal(m.Community) || !got.Version.Equal(m.Version) || !got.UDPPort.Equal(m.UDPPort) {
		return fmt.Errorf("after the change the switch reports the target as present=%v, version=%s, udp_port=%s, community matches=%v",
			found, got.Version, got.UDPPort, got.Community.Equal(m.Community))
	}
	return nil
}

func (r *snmpTrapTargetResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m snmpTrapTargetModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	probe := m
	if found, err := r.read(ctx, &probe); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if found {
		resp.Diagnostics.AddError("Trap target already exists", fmt.Sprintf("%s is already a trap target. Import it instead.", m.Address.ValueString()))
		return
	}
	if err := r.set(ctx, &m, false); err != nil {
		resp.Diagnostics.AddError("Cannot create SNMP trap target", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpTrapTargetResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m snmpTrapTargetModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := r.read(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpTrapTargetResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m snmpTrapTargetModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &m, true); err != nil {
		resp.Diagnostics.AddError("Cannot update SNMP trap target", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpTrapTargetResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m snmpTrapTargetModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Configure(ctx, nil, []string{"no " + trapTargetPrefix + " " + m.Address.ValueString()}); err != nil {
		resp.Diagnostics.AddError("Cannot delete SNMP trap target", err.Error())
	}
}

func (r *snmpTrapTargetResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("address"), req, resp)
}
