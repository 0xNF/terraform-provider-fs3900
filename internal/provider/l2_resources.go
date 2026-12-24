package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var portNameRE = regexp.MustCompile(`^[0-9]+/[0-9]+$`)

// ------------------------------------------------------------- static MAC

type staticMACResource struct{ client *cli.Client }

func newStaticMACResource() resource.Resource { return &staticMACResource{} }

var (
	_ resource.ResourceWithConfigure   = (*staticMACResource)(nil)
	_ resource.ResourceWithImportState = (*staticMACResource)(nil)
)

type staticMACModel struct {
	ID        types.String `tfsdk:"id"`
	MAC       types.String `tfsdk:"mac"`
	VLANID    types.Int64  `tfsdk:"vlan_id"`
	Interface types.String `tfsdk:"interface"`
}

func (r *staticMACResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_static_mac"
}

func (r *staticMACResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A permanent static entry in the MAC address table. Import with `mac/vlan`, the MAC in lower case as the switch prints it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"mac": schema.StringAttribute{
				Required:    true,
				Description: "MAC address as the switch prints it, e.g. `00-11-22-33-44-55`.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile(`^[0-9A-Fa-f]{2}(-[0-9A-Fa-f]{2}){5}$`), "must look like 00-11-22-33-44-55"),
				},
				PlanModifiers: replace,
			},
			"vlan_id": schema.Int64Attribute{
				Required:      true,
				Description:   "VLAN the address is in, 1-4094.",
				Validators:    []validator.Int64{int64validator.Between(1, 4094)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"interface": schema.StringAttribute{
				Required:      true,
				Description:   "Port the address is behind, e.g. `1/9`.",
				Validators:    []validator.String{stringvalidator.RegexMatches(portNameRE, "must look like 1/5")},
				PlanModifiers: replace,
			},
		},
	}
}

func (r *staticMACResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// find returns the port of the entry for mac in vlan, "" if there is none.
// Lines look like
// `mac-address-table static 00-11-22-33-44-55 interface ethernet 1/9  vlan 100  permanent`.
func (r *staticMACResource) find(ctx context.Context, mac string, vlan int64) (string, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return "", err
	}
	for _, v := range valuesOf(rc, "mac-address-table static") {
		f := strings.Fields(v)
		if len(f) >= 6 && strings.EqualFold(f[0], mac) && f[1] == "interface" && f[2] == "ethernet" && f[4] == "vlan" && f[5] == strconv.FormatInt(vlan, 10) {
			return f[3], nil
		}
	}
	return "", nil
}

func (r *staticMACResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m staticMACModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	mac, vlan := m.MAC.ValueString(), m.VLANID.ValueInt64()
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if _, ok := rc.VLANs[int(vlan)]; !ok {
		resp.Diagnostics.AddAttributeError(path.Root("vlan_id"), "VLAN does not exist", fmt.Sprintf("VLAN %d is not in the VLAN database.", vlan))
		return
	}
	cmd := fmt.Sprintf("mac-address-table static %s interface ethernet %s vlan %d", mac, m.Interface.ValueString(), vlan)
	if err := r.client.Configure(ctx, nil, []string{cmd}); err != nil {
		resp.Diagnostics.AddError("Cannot create static MAC entry", err.Error())
		return
	}
	// The entry is not always in the running-config straight away (seen
	// on the real switch: missing in a read sent right after the command,
	// present seconds later), so look more than once.
	port, err := r.find(ctx, mac, vlan)
	for try := 0; try < 5 && err == nil && port == ""; try++ {
		tflog.Debug(ctx, "static MAC entry not in the running-config yet, reading again")
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
		r.client.Invalidate()
		port, err = r.find(ctx, mac, vlan)
	}
	if err != nil || port != m.Interface.ValueString() {
		resp.Diagnostics.AddError("Static MAC entry missing after apply",
			fmt.Sprintf("Expected %s in VLAN %d on port %s; the running-config has it on %q (%v).", mac, vlan, m.Interface.ValueString(), port, err))
		return
	}
	m.ID = types.StringValue(fmt.Sprintf("%s/%d", strings.ToLower(mac), vlan))
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *staticMACResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m staticMACModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	port, err := r.find(ctx, m.MAC.ValueString(), m.VLANID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if port == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	m.Interface = types.StringValue(port)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// ImportState takes `mac/vlan`, e.g. `00-11-22-aa-bb-55/100`.
func (r *staticMACResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	mac, vlan, ok := strings.Cut(req.ID, "/")
	id, err := strconv.ParseInt(vlan, 10, 64)
	if !ok || err != nil || mac == "" {
		resp.Diagnostics.AddError("Invalid import id", "Expected `mac/vlan`, e.g. `00-11-22-aa-bb-55/100`.")
		return
	}
	mac = strings.ToLower(mac)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), fmt.Sprintf("%s/%d", mac, id))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("mac"), mac)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("vlan_id"), id)...)
}

func (r *staticMACResource) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {
	// Every argument replaces the resource.
}

func (r *staticMACResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m staticMACModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cmd := fmt.Sprintf("no mac-address-table static %s vlan %d", m.MAC.ValueString(), m.VLANID.ValueInt64())
	if err := r.client.Configure(ctx, nil, []string{cmd}); err != nil {
		resp.Diagnostics.AddError("Cannot delete static MAC entry", err.Error())
	}
}

// --------------------------------------------------------- mirror session

type mirrorSessionResource struct{ client *cli.Client }

func newMirrorSessionResource() resource.Resource { return &mirrorSessionResource{} }

var (
	_ resource.ResourceWithConfigure   = (*mirrorSessionResource)(nil)
	_ resource.ResourceWithImportState = (*mirrorSessionResource)(nil)
)

type mirrorSessionModel struct {
	ID          types.String `tfsdk:"id"`
	Session     types.Int64  `tfsdk:"session"`
	Sources     types.Set    `tfsdk:"sources"`
	Direction   types.String `tfsdk:"direction"`
	Destination types.String `tfsdk:"destination"`
}

func (r *mirrorSessionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_mirror_session"
}

func (r *mirrorSessionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A port mirroring session: traffic of the source ports is copied to the destination port. " +
			"Any change rebuilds the session. Import with the session number.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"session": schema.Int64Attribute{
				Required:      true,
				Description:   "Session number, 1-4.",
				Validators:    []validator.Int64{int64validator.Between(1, 4)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"sources": schema.SetAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "Ports whose traffic is mirrored, e.g. `[\"1/9\"]`.",
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.RegexMatches(portNameRE, "must look like 1/5")),
				},
			},
			"direction": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("both"),
				Description: "Which traffic of the sources is mirrored: `both` (default), `rx` or `tx`.",
				Validators:  []validator.String{stringvalidator.OneOf("both", "rx", "tx")},
			},
			"destination": schema.StringAttribute{
				Required:    true,
				Description: "Port the copies are sent out of, e.g. `1/10`. It stops being an ordinary port while the session exists.",
				Validators:  []validator.String{stringvalidator.RegexMatches(portNameRE, "must look like 1/5")},
			},
		},
	}
}

func (r *mirrorSessionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// read fills m from the switch; false if the session does not exist. Lines:
// `monitor session 1 source interface ethernet 1/9,11 both` (one line per
// direction, ports merged into a list)
// `monitor session 1 destination interface ethernet 1/10 untagged`
func (r *mirrorSessionResource) read(ctx context.Context, m *mirrorSessionModel, diags *diag.Diagnostics) bool {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return false
	}
	n := m.Session.ValueInt64()
	sources, direction, destination := []string{}, "", ""
	for _, v := range valuesOf(rc, fmt.Sprintf("monitor session %d", n)) {
		f := strings.Fields(v)
		if len(f) < 4 || f[1] != "interface" || f[2] != "ethernet" {
			continue
		}
		switch f[0] {
		case "source":
			sources = append(sources, cli.ParsePortList(f[3])...)
			if direction == "" {
				direction = "both"
				if len(f) > 4 {
					direction = f[4]
				}
			}
		case "destination":
			destination = f[3]
		}
	}
	if len(sources) == 0 && destination == "" {
		return false
	}
	set, d := types.SetValueFrom(ctx, types.StringType, sources)
	diags.Append(d...)
	m.ID = types.StringValue(strconv.FormatInt(n, 10))
	m.Sources, m.Direction, m.Destination = set, types.StringValue(direction), types.StringValue(destination)
	return true
}

func (r *mirrorSessionResource) build(ctx context.Context, m *mirrorSessionModel, rebuild bool, diags *diag.Diagnostics) {
	n := m.Session.ValueInt64()
	var sources []string
	diags.Append(m.Sources.ElementsAs(ctx, &sources, false)...)
	if diags.HasError() {
		return
	}
	var cmds []string
	if rebuild {
		cmds = append(cmds, fmt.Sprintf("no monitor session %d", n))
	}
	for _, port := range sources {
		if port == m.Destination.ValueString() {
			diags.AddAttributeError(path.Root("destination"), "Destination is also a source", "A port cannot mirror to itself.")
			return
		}
		cmds = append(cmds, fmt.Sprintf("monitor session %d source interface ethernet %s %s", n, port, m.Direction.ValueString()))
	}
	cmds = append(cmds, fmt.Sprintf("monitor session %d destination interface ethernet %s", n, m.Destination.ValueString()))
	if err := r.client.Configure(ctx, nil, cmds); err != nil {
		diags.AddError("Cannot configure mirror session", err.Error())
	}
	if !r.read(ctx, m, diags) && !diags.HasError() {
		diags.AddError("Mirror session missing after apply", fmt.Sprintf("Session %d is not in the running-config.", n))
	}
}

func (r *mirrorSessionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m mirrorSessionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	existing := mirrorSessionModel{Session: m.Session}
	var scratch diag.Diagnostics
	if r.read(ctx, &existing, &scratch) {
		resp.Diagnostics.AddError("Mirror session already exists",
			fmt.Sprintf("Session %d is configured on the switch. Import it instead.", m.Session.ValueInt64()))
		return
	}
	r.build(ctx, &m, false, &resp.Diagnostics)
	if !m.ID.IsUnknown() && !m.ID.IsNull() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *mirrorSessionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m mirrorSessionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.build(ctx, &m, true, &resp.Diagnostics)
	if !m.ID.IsUnknown() && !m.ID.IsNull() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *mirrorSessionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m mirrorSessionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !r.read(ctx, &m, &resp.Diagnostics) {
		if !resp.Diagnostics.HasError() {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mirrorSessionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m mirrorSessionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Configure(ctx, nil, []string{fmt.Sprintf("no monitor session %d", m.Session.ValueInt64())}); err != nil {
		resp.Diagnostics.AddError("Cannot delete mirror session", err.Error())
	}
}

func (r *mirrorSessionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.Atoi(req.ID)
	if err != nil || n < 1 || n > 4 {
		resp.Diagnostics.AddError("Invalid import id", "Expected a session number, 1-4.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("session"), int64(n))...)
}
