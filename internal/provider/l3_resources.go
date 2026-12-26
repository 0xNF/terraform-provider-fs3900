package provider

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// These two resources can cut the provider, and whoever runs it, off from
// the switch. Each refuses the changes that would certainly do so: taking
// away the address the session is connected to, and removing the default
// route. Those are left to the console.

type ipv4Validator struct{}

func (ipv4Validator) Description(context.Context) string { return "must be a dotted IPv4 address" }
func (ipv4Validator) MarkdownDescription(context.Context) string {
	return "must be a dotted IPv4 address"
}
func (ipv4Validator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if ip := net.ParseIP(req.ConfigValue.ValueString()); ip == nil || ip.To4() == nil || strings.Contains(req.ConfigValue.ValueString(), ":") {
		resp.Diagnostics.AddAttributeError(req.Path, "Not an IPv4 address", fmt.Sprintf("%q must look like 192.0.2.1.", req.ConfigValue.ValueString()))
	}
}

// ------------------------------------------------------------ static route

type staticRouteResource struct{ client *cli.Client }

func newStaticRouteResource() resource.Resource { return &staticRouteResource{} }

var (
	_ resource.ResourceWithConfigure   = (*staticRouteResource)(nil)
	_ resource.ResourceWithImportState = (*staticRouteResource)(nil)
)

type staticRouteModel struct {
	ID          types.String `tfsdk:"id"`
	Destination types.String `tfsdk:"destination"`
	Netmask     types.String `tfsdk:"netmask"`
	Gateway     types.String `tfsdk:"gateway"`
}

func (m *staticRouteModel) line() string {
	return fmt.Sprintf("ip route %s %s %s", m.Destination.ValueString(), m.Netmask.ValueString(), m.Gateway.ValueString())
}

func (r *staticRouteResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_static_route"
}

func (r *staticRouteResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	addr := func(description string) schema.StringAttribute {
		return schema.StringAttribute{
			Required:      true,
			Description:   description,
			Validators:    []validator.String{ipv4Validator{}},
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
		}
	}
	resp.Schema = schema.Schema{
		Description: "A static IPv4 route (`ip route`). The default route (0.0.0.0 0.0.0.0) can be imported and read, " +
			"but this resource refuses to remove it: that is usually the way back to whoever is running this. " +
			"Import with `destination/netmask/gateway`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"destination": addr("Destination network, e.g. `198.51.100.0`."),
			"netmask":     addr("Its netmask, e.g. `255.255.255.0`."),
			"gateway":     addr("Next hop."),
		},
	}
}

func (r *staticRouteResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

func (r *staticRouteResource) exists(ctx context.Context, m *staticRouteModel) (bool, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return false, err
	}
	return hasLine(rc, m.line()), nil
}

func (r *staticRouteResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m staticRouteModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if ok, err := r.exists(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if ok {
		resp.Diagnostics.AddError("Route already exists", fmt.Sprintf("`%s` is already configured. Import it instead.", m.line()))
		return
	}
	if err := r.client.Configure(ctx, nil, []string{m.line()}); err != nil {
		resp.Diagnostics.AddError("Cannot create route", err.Error())
		return
	}
	if ok, err := r.exists(ctx, &m); err != nil || !ok {
		resp.Diagnostics.AddError("Route missing after apply", fmt.Sprintf("`%s` is not in the running-config (%v).", m.line(), err))
		return
	}
	m.ID = types.StringValue(strings.Join([]string{m.Destination.ValueString(), m.Netmask.ValueString(), m.Gateway.ValueString()}, "/"))
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *staticRouteResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m staticRouteModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ok, err := r.exists(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !ok {
		resp.State.RemoveResource(ctx)
	}
}

func (r *staticRouteResource) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {
	// Every argument replaces the resource.
}

func (r *staticRouteResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m staticRouteModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m.Destination.ValueString() == "0.0.0.0" && m.Netmask.ValueString() == "0.0.0.0" {
		resp.Diagnostics.AddError("Refusing to remove the default route",
			"Without it the switch cannot answer anything outside its own networks, which may include you. "+
				"To stop managing it, use `tofu state rm`; to change it, do so from the console.")
		return
	}
	if err := r.client.Configure(ctx, nil, []string{"no " + m.line()}); err != nil {
		resp.Diagnostics.AddError("Cannot delete route", err.Error())
	}
}

func (r *staticRouteResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) != 3 {
		resp.Diagnostics.AddError("Invalid import id", "Expected destination/netmask/gateway, e.g. 0.0.0.0/0.0.0.0/192.0.2.1.")
		return
	}
	for i, name := range []string{"destination", "netmask", "gateway"} {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(name), parts[i])...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// ---------------------------------------------------------- VLAN interface

type vlanInterfaceResource struct{ client *cli.Client }

func newVLANInterfaceResource() resource.Resource { return &vlanInterfaceResource{} }

var (
	_ resource.ResourceWithConfigure   = (*vlanInterfaceResource)(nil)
	_ resource.ResourceWithImportState = (*vlanInterfaceResource)(nil)
)

type vlanInterfaceModel struct {
	ID        types.String `tfsdk:"id"`
	VLANID    types.Int64  `tfsdk:"vlan_id"`
	IPAddress types.String `tfsdk:"ip_address"`
	Netmask   types.String `tfsdk:"netmask"`
}

func (r *vlanInterfaceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vlan_interface"
}

func (r *vlanInterfaceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The switch's own IPv4 address in a VLAN (`interface vlan N`). " +
			"The address this provider is connected to can be imported and read, but not changed or removed here. " +
			"IPv6 addresses are `fs3900_vlan_interface_ipv6`. Destroying the resource removes the address, and the VLAN interface if nothing else is set on it. " +
			"Import with the VLAN id.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"vlan_id": schema.Int64Attribute{
				Required:      true,
				Description:   "VLAN id, 1-4094.",
				Validators:    []validator.Int64{int64validator.Between(1, 4094)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"ip_address": schema.StringAttribute{
				Required:    true,
				Description: "The switch's IPv4 address in the VLAN, e.g. `192.0.2.1`.",
				Validators:  []validator.String{ipv4Validator{}},
			},
			"netmask": schema.StringAttribute{
				Required:    true,
				Description: "Dotted netmask, e.g. `255.255.255.0`.",
				Validators:  []validator.String{ipv4Validator{}},
			},
		},
	}
}

func (r *vlanInterfaceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// current returns the interface's address and mask, and whether the
// interface exists at all.
func (r *vlanInterfaceResource) current(ctx context.Context, vlan int64) (addr, mask string, exists bool, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return "", "", false, err
	}
	ifc, ok := rc.Interfaces["vlan "+strconv.FormatInt(vlan, 10)]
	if !ok {
		return "", "", false, nil
	}
	return ifc.IPAddress, ifc.Netmask, true, nil
}

// guard refuses to touch the address the session runs over.
func (r *vlanInterfaceResource) guard(ctx context.Context, addr string, diags *diag.Diagnostics) bool {
	if addr == "" {
		return true
	}
	peer, err := r.client.PeerIP(ctx)
	if err != nil {
		diags.AddError("Cannot connect", err.Error())
		return false
	}
	if peer == addr {
		diags.AddError("Refusing to change the management address",
			fmt.Sprintf("%s is the address this provider reaches the switch by. Changing or removing it would cut the connection "+
				"half-way through. Do that from the console; to stop managing it, use `tofu state rm`.", addr))
		return false
	}
	return true
}

func (r *vlanInterfaceResource) set(ctx context.Context, m *vlanInterfaceModel, diags *diag.Diagnostics) {
	vlan := m.VLANID.ValueInt64()
	cmd := fmt.Sprintf("ip address %s %s", m.IPAddress.ValueString(), m.Netmask.ValueString())
	if err := r.client.Configure(ctx, []string{fmt.Sprintf("interface vlan %d", vlan)}, []string{cmd}); err != nil {
		diags.AddError("Cannot configure VLAN interface", err.Error())
		return
	}
	addr, mask, _, err := r.current(ctx, vlan)
	if err != nil || addr != m.IPAddress.ValueString() || mask != m.Netmask.ValueString() {
		diags.AddError("Address not set", fmt.Sprintf("interface vlan %d has %q %q after setting %s (%v).", vlan, addr, mask, cmd, err))
		return
	}
	m.ID = types.StringValue(fmt.Sprintf("vlan %d", vlan))
}

func (r *vlanInterfaceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m vlanInterfaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	vlan := m.VLANID.ValueInt64()
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if _, ok := rc.VLANs[int(vlan)]; !ok {
		resp.Diagnostics.AddAttributeError(path.Root("vlan_id"), "VLAN does not exist", fmt.Sprintf("VLAN %d is not in the VLAN database.", vlan))
		return
	}
	if ifc, ok := rc.Interfaces[fmt.Sprintf("vlan %d", vlan)]; ok && ifc.IPAddress != "" {
		resp.Diagnostics.AddError("VLAN interface already has an address",
			fmt.Sprintf("interface vlan %d has %s %s. Import it instead.", vlan, ifc.IPAddress, ifc.Netmask))
		return
	}
	r.set(ctx, &m, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *vlanInterfaceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m vlanInterfaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	addr, mask, exists, err := r.current(ctx, m.VLANID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !exists || addr == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	m.ID = types.StringValue(fmt.Sprintf("vlan %d", m.VLANID.ValueInt64()))
	m.IPAddress, m.Netmask = types.StringValue(addr), types.StringValue(mask)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *vlanInterfaceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior vlanInterfaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !r.guard(ctx, prior.IPAddress.ValueString(), &resp.Diagnostics) {
		return
	}
	r.set(ctx, &m, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *vlanInterfaceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m vlanInterfaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	vlan := m.VLANID.ValueInt64()
	addr, _, exists, err := r.current(ctx, vlan)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !exists {
		return
	}
	if !r.guard(ctx, addr, &resp.Diagnostics) {
		return
	}
	// Only the address: `no interface vlan N` would take the IPv6 addresses
	// along, which are not this resource's, and may carry the session.
	if addr != "" {
		if err := r.client.Configure(ctx, []string{sviContext(vlan)}, []string{"no ip address"}); err != nil {
			resp.Diagnostics.AddError("Cannot remove the address", err.Error())
			return
		}
	}
	removeEmptyVLANInterface(ctx, r.client, vlan, &resp.Diagnostics)
}

func (r *vlanInterfaceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.Atoi(req.ID)
	if err != nil || n < 1 || n > 4094 {
		resp.Diagnostics.AddError("Invalid import id", "Expected a VLAN id.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("vlan_id"), int64(n))...)
}
