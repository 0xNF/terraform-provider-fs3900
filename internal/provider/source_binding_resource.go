package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// A static IP source guard binding. Sent as
//
//	ip source binding [mode acl|mac] mac M vlan V ip A interface ethernet P
//
// and printed always with the mode, `acl` when none was given. Removed with
// `no ip source binding mode T M A`: the MAC without its keyword, then the
// address, no VLAN.

// The IPv6 form has no table:
//
//	ipv6 source binding mac M vlan V ipv6 A interface ethernet P
//	no ipv6 source binding M A
//
// with the address printed in lower case.
type sourceBindingResource struct {
	v6     bool
	client *cli.Client
}

func newSourceBindingResource() resource.Resource     { return &sourceBindingResource{} }
func newIPv6SourceBindingResource() resource.Resource { return &sourceBindingResource{v6: true} }

var ipv6RE = regexp.MustCompile(`^[0-9a-f:]+$`)

var (
	_ resource.ResourceWithConfigure   = (*sourceBindingResource)(nil)
	_ resource.ResourceWithImportState = (*sourceBindingResource)(nil)

	dashedMACRE = regexp.MustCompile(`^[0-9a-f]{2}(-[0-9a-f]{2}){5}$`)
	ipv4RE      = regexp.MustCompile(`^\d{1,3}(\.\d{1,3}){3}$`)
)

type sourceBindingModel struct {
	Table     types.String `tfsdk:"table"`
	MAC       types.String `tfsdk:"mac"`
	IPAddress types.String `tfsdk:"ip_address"`
	VLANID    types.Int64  `tfsdk:"vlan_id"`
	Port      types.String `tfsdk:"port"`
}

func (r *sourceBindingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_ip_source_binding"
	if r.v6 {
		resp.TypeName = req.ProviderTypeName + "_ipv6_source_binding"
	}
}

func (r *sourceBindingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replaceS := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A static IP source guard entry: this address, with this MAC, is allowed on this port in this VLAN. " +
			"Used by `ip_source_guard` of fs3900_interface. Any change replaces the entry. Import with `<table>/<mac>/<ip address>`." + configOnlyNote,
		Attributes: map[string]schema.Attribute{
			"table": schema.StringAttribute{
				Optional: true, Computed: true,
				Default:       stringdefault.StaticString("acl"),
				Description:   "Binding table the entry goes to: `acl` (default) or `mac`.",
				Validators:    []validator.String{stringvalidator.OneOf("acl", "mac")},
				PlanModifiers: replaceS,
			},
			"mac": schema.StringAttribute{
				Required:      true,
				Description:   "MAC address, lower case with dashes: `00-11-22-aa-bb-cc`.",
				Validators:    []validator.String{stringvalidator.RegexMatches(dashedMACRE, "must look like 00-11-22-aa-bb-cc, in lower case")},
				PlanModifiers: replaceS,
			},
			"ip_address": schema.StringAttribute{
				Required:      true,
				Description:   "IPv4 address.",
				Validators:    []validator.String{stringvalidator.RegexMatches(ipv4RE, "must be an IPv4 address")},
				PlanModifiers: replaceS,
			},
			"vlan_id": schema.Int64Attribute{
				Required:      true,
				Description:   "VLAN id, 1-4094.",
				Validators:    []validator.Int64{int64validator.Between(1, 4094)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"port": schema.StringAttribute{
				Required:      true,
				Description:   "Ethernet port, e.g. `1/9`.",
				Validators:    []validator.String{stringvalidator.RegexMatches(portNameRE, "must look like 1/5")},
				PlanModifiers: replaceS,
			},
		},
	}
	if r.v6 {
		resp.Schema.Description = "A static IPv6 source guard entry: this address, with this MAC, is allowed on this port in this VLAN. " +
			"Used by `ipv6_source_guard` of fs3900_interface. Any change replaces the entry. Import with `<mac>/<ipv6 address>`." + configOnlyNote
		resp.Schema.Attributes["table"] = schema.StringAttribute{
			Computed:    true,
			Default:     stringdefault.StaticString(""),
			Description: "Unused; IPv6 entries have no table.",
		}
		resp.Schema.Attributes["ip_address"] = schema.StringAttribute{
			Required:      true,
			Description:   "IPv6 address as the switch prints it: lower case, shortened, e.g. `2001:db8::9`.",
			Validators:    []validator.String{stringvalidator.RegexMatches(ipv6RE, "must be an IPv6 address in lower case")},
			PlanModifiers: replaceS,
		}
	}
}

func (r *sourceBindingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// find fills VLAN and port from the switch; false if there is no such entry.
func (r *sourceBindingResource) find(ctx context.Context, m *sourceBindingModel) (bool, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return false, err
	}
	for _, l := range rc.LinesIn("") {
		f := strings.Fields(l)
		if r.v6 {
			// ipv6 source binding mac M vlan V ipv6 A interface ethernet P
			if len(f) != 12 || !strings.HasPrefix(l, "ipv6 source binding mac ") || f[5] != "vlan" || f[7] != "ipv6" {
				continue
			}
			if !strings.EqualFold(f[4], m.MAC.ValueString()) || f[8] != m.IPAddress.ValueString() {
				continue
			}
			vlan, _ := strconv.ParseInt(f[6], 10, 64)
			m.VLANID, m.Port, m.Table = types.Int64Value(vlan), types.StringValue(f[11]), types.StringValue("")
			return true, nil
		}
		// ip source binding mode T mac M vlan V ip A interface ethernet P
		if len(f) != 14 || !strings.HasPrefix(l, "ip source binding mode ") || f[5] != "mac" || f[7] != "vlan" || f[9] != "ip" {
			continue
		}
		if f[4] != m.Table.ValueString() || !strings.EqualFold(f[6], m.MAC.ValueString()) || f[10] != m.IPAddress.ValueString() {
			continue
		}
		vlan, _ := strconv.ParseInt(f[8], 10, 64)
		m.VLANID, m.Port = types.Int64Value(vlan), types.StringValue(f[13])
		return true, nil
	}
	return false, nil
}

func (r *sourceBindingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m sourceBindingModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	want := m
	if ok, err := r.find(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if ok {
		resp.Diagnostics.AddError("Binding already exists", fmt.Sprintf("The %s table already binds %s to %s. Import it instead.",
			want.Table.ValueString(), want.MAC.ValueString(), want.IPAddress.ValueString()))
		return
	}
	cmd := fmt.Sprintf("ip source binding mode %s mac %s vlan %d ip %s interface ethernet %s",
		want.Table.ValueString(), want.MAC.ValueString(), want.VLANID.ValueInt64(), want.IPAddress.ValueString(), want.Port.ValueString())
	if r.v6 {
		cmd = fmt.Sprintf("ipv6 source binding mac %s vlan %d ipv6 %s interface ethernet %s",
			want.MAC.ValueString(), want.VLANID.ValueInt64(), want.IPAddress.ValueString(), want.Port.ValueString())
	}
	if err := r.client.Configure(ctx, nil, []string{cmd}); err != nil {
		resp.Diagnostics.AddError("Cannot create source binding", err.Error())
		return
	}
	m = want
	if ok, err := r.find(ctx, &m); err != nil || !ok {
		resp.Diagnostics.AddError("Source binding missing after create", fmt.Sprintf("The switch accepted %q but does not list the entry (%v).", cmd, err))
		return
	}
	if !m.VLANID.Equal(want.VLANID) || !m.Port.Equal(want.Port) {
		resp.Diagnostics.AddError("Source binding differs after create",
			fmt.Sprintf("The switch lists it in VLAN %d on port %s.", m.VLANID.ValueInt64(), m.Port.ValueString()))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *sourceBindingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m sourceBindingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ok, err := r.find(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !ok {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *sourceBindingResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Unexpected update", "Every argument of fs3900_ip_source_binding forces replacement.")
}

func (r *sourceBindingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m sourceBindingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if ok, err := r.find(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if !ok {
		return
	}
	cmd := fmt.Sprintf("no ip source binding mode %s %s %s", m.Table.ValueString(), m.MAC.ValueString(), m.IPAddress.ValueString())
	if r.v6 {
		cmd = fmt.Sprintf("no ipv6 source binding %s %s", m.MAC.ValueString(), m.IPAddress.ValueString())
	}
	if err := r.client.Configure(ctx, nil, []string{cmd}); err != nil {
		resp.Diagnostics.AddError("Cannot delete source binding", err.Error())
		return
	}
	if ok, err := r.find(ctx, &m); err != nil || ok {
		resp.Diagnostics.AddError("Source binding still present", fmt.Sprintf("The switch still lists the entry after %q (%v).", cmd, err))
	}
}

func (r *sourceBindingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	f := strings.Split(req.ID, "/")
	if r.v6 {
		if len(f) != 2 || !dashedMACRE.MatchString(f[0]) || !ipv6RE.MatchString(f[1]) {
			resp.Diagnostics.AddError("Invalid import id", "Expected `<mac>/<ipv6 address>`, e.g. `00-11-22-aa-bb-cc/2001:db8::9`.")
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("table"), "")...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("mac"), f[0])...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("ip_address"), f[1])...)
		return
	}
	if len(f) != 3 || (f[0] != "acl" && f[0] != "mac") || !dashedMACRE.MatchString(f[1]) || !ipv4RE.MatchString(f[2]) {
		resp.Diagnostics.AddError("Invalid import id", "Expected `<table>/<mac>/<ip address>`, e.g. `acl/00-11-22-aa-bb-cc/192.0.2.9`.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("table"), f[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("mac"), f[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("ip_address"), f[2])...)
}
