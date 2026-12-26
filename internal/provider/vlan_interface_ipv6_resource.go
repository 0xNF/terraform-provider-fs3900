package provider

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

const (
	ipv6EnableLine     = "ipv6 enable"
	ipv6AddressPrefix  = "ipv6 address "
	ipv6RASuppressLine = "ipv6 nd ra suppress"
)

// IPv6Settings are the IPv6 lines of one `interface vlan N` block.
type IPv6Settings struct {
	Enabled    bool     // `ipv6 enable` is printed; an address turns IPv6 on without it
	SuppressRA bool     // `ipv6 nd ra suppress` is printed
	Addresses  []string // as printed, e.g. "2001:db8::4/76", "fe80::1 link-local"
}

// ParseIPv6Settings reads them from the block's lines.
func ParseIPv6Settings(lines []string) IPv6Settings {
	var s IPv6Settings
	for _, l := range lines {
		if a, ok := strings.CutPrefix(l, ipv6AddressPrefix); ok {
			s.Addresses = append(s.Addresses, a)
		} else if l == ipv6EnableLine {
			s.Enabled = true
		} else if l == ipv6RASuppressLine {
			s.SuppressRA = true
		}
	}
	return s
}

// addressKey is what two spellings of one address have in common.
func addressKey(s string) string {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.String()
	}
	return s
}

func addressKeys(addrs []string) map[string]string {
	out := make(map[string]string, len(addrs))
	for _, a := range addrs {
		out[addressKey(a)] = a
	}
	return out
}

func sameAddresses(a, b []string) bool {
	ka, kb := addressKeys(a), addressKeys(b)
	for k := range ka {
		if _, ok := kb[k]; !ok {
			return false
		}
	}
	return len(ka) == len(kb)
}

// respell returns addrs, each written as in like if it is there.
func respell(addrs, like []string) []string {
	spelling := addressKeys(like)
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if s, ok := spelling[addressKey(a)]; ok {
			a = s
		}
		out = append(out, a)
	}
	return out
}

// ipv6Commands turns cur into want, and lists the addresses that go. Old
// addresses go first: the switch refuses one that overlaps with another.
// Router advertisements are stopped before IPv6 comes up.
func ipv6Commands(cur, want IPv6Settings) (cmds, removed []string) {
	if want.SuppressRA && !cur.SuppressRA {
		cmds = append(cmds, ipv6RASuppressLine)
	}
	if want.Enabled && !cur.Enabled {
		cmds = append(cmds, ipv6EnableLine)
	}
	have, wanted := addressKeys(cur.Addresses), addressKeys(want.Addresses)
	for _, a := range cur.Addresses {
		if _, ok := wanted[addressKey(a)]; !ok {
			removed = append(removed, a)
			cmds = append(cmds, "no "+ipv6AddressPrefix+a)
		}
	}
	add := make([]string, 0, len(wanted))
	for k := range wanted {
		if _, ok := have[k]; !ok {
			add = append(add, k)
		}
	}
	sort.Strings(add)
	for _, a := range add {
		cmds = append(cmds, ipv6AddressPrefix+a)
	}
	// Refused while there are addresses, so last.
	if cur.Enabled && !want.Enabled {
		cmds = append(cmds, "no "+ipv6EnableLine)
	}
	if cur.SuppressRA && !want.SuppressRA {
		cmds = append(cmds, "no "+ipv6RASuppressLine)
	}
	return cmds, removed
}

// carriesPeer tells whether taking the addresses away, or IPv6 altogether,
// would cut a session connected to peer.
func carriesPeer(peer string, removed []string, turnsOff bool) bool {
	ip, err := netip.ParseAddr(peer)
	if err != nil || ip.Unmap().Is4() {
		return false
	}
	ip = ip.WithZone("")
	// The switch makes its link-local address itself and does not print it.
	if turnsOff && ip.IsLinkLocalUnicast() {
		return true
	}
	for _, r := range removed {
		addr, kind, _ := strings.Cut(r, " ")
		if p, err := netip.ParsePrefix(addr); err == nil {
			if p.Addr() == ip || (kind == "eui-64" && p.Contains(ip)) {
				return true
			}
		} else if a, err := netip.ParseAddr(addr); err == nil && a == ip {
			return true
		}
	}
	return false
}

type vlanInterfaceIPv6Resource struct{ client *cli.Client }

func newVLANInterfaceIPv6Resource() resource.Resource { return &vlanInterfaceIPv6Resource{} }

var (
	_ resource.ResourceWithConfigure      = (*vlanInterfaceIPv6Resource)(nil)
	_ resource.ResourceWithImportState    = (*vlanInterfaceIPv6Resource)(nil)
	_ resource.ResourceWithModifyPlan     = (*vlanInterfaceIPv6Resource)(nil)
	_ resource.ResourceWithValidateConfig = (*vlanInterfaceIPv6Resource)(nil)
)

type vlanInterfaceIPv6Model struct {
	ID        types.String `tfsdk:"id"`
	VLANID    types.Int64  `tfsdk:"vlan_id"`
	Enabled   types.Bool   `tfsdk:"enabled"`
	Addresses types.Set    `tfsdk:"addresses"`
	RouterAdv types.Bool   `tfsdk:"router_advertisements"`
}

func (r *vlanInterfaceIPv6Resource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vlan_interface_ipv6"
}

func (r *vlanInterfaceIPv6Resource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	flag := func(description string) schema.BoolAttribute {
		return schema.BoolAttribute{
			Optional: true, Computed: true,
			Description:   description + " Not managed if not set.",
			PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
		}
	}
	resp.Schema = schema.Schema{
		Description: "The switch's own IPv6 addresses in a VLAN (`interface vlan N`). Its IPv4 address there is `fs3900_vlan_interface`; " +
			"either works without the other. " +
			"The address this provider is connected to can be imported and read, but not changed or removed here. " +
			"Destroying the resource removes the VLAN's IPv6 settings, and the VLAN interface if nothing else is set on it. " +
			"Import with the VLAN id." + configOnlyNote,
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
			"enabled": flag("Turn IPv6 on by itself (`ipv6 enable`), which gives the switch a link-local address. " +
				"An address in `addresses` turns IPv6 on without this, so `false` needs `addresses` to be empty."),
			"addresses": schema.SetAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "All IPv6 addresses of the switch in this VLAN, each with its prefix length, e.g. `2001:db8::4/64`. " +
					"Managed exactly: others are removed, and `[]` means there are none. " +
					"Spelling does not matter (`00ff` is `ff`). The switch refuses addresses whose prefixes overlap, " +
					"so there can be one per subnet. " +
					"Link-local addresses the switch makes itself are not listed; a link-local or EUI-64 address set by hand is, " +
					"to be removed, as this resource cannot set those.",
			},
			"router_advertisements": flag("Whether the switch may send router advertisements in this VLAN. " +
				"`false` sets `ipv6 nd ra suppress`, which is off by default. " +
				"Recommended where the switch is not the router: a host that hears one may use the switch as its default gateway."),
		},
	}
}

func (r *vlanInterfaceIPv6Resource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req, resp)
}

func (r *vlanInterfaceIPv6Resource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m vlanInterfaceIPv6Model
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	vals, _ := setStrings(m.Addresses)
	if known(m.Enabled) && !m.Enabled.ValueBool() && len(m.Addresses.Elements()) > 0 {
		resp.Diagnostics.AddAttributeError(path.Root("enabled"), "IPv6 cannot be off with addresses",
			"An address turns IPv6 on, and the switch refuses to turn it off while there is one. Leave `enabled` out, or empty `addresses`.")
	}
	list := make([]string, 0, len(vals))
	for v := range vals {
		list = append(list, v)
	}
	sort.Strings(list)
	if msg := checkIPv6Addresses(list); msg != "" {
		resp.Diagnostics.AddAttributeError(path.Root("addresses"), "Invalid IPv6 addresses", msg)
	}
}

// checkIPv6Addresses says what is wrong with a list of addresses, if anything.
func checkIPv6Addresses(list []string) string {
	var seen []netip.Prefix
	for _, v := range list {
		p, err := netip.ParsePrefix(v)
		switch {
		case err != nil || !p.Addr().Is6() || p.Addr().Is4In6():
			return fmt.Sprintf("%q must be an IPv6 address with its prefix length, like 2001:db8::4/64.", v)
		case p.Addr().IsLinkLocalUnicast():
			return fmt.Sprintf("%q is a link-local address. The switch makes its own; setting one is not supported.", v)
		case p.Addr().IsMulticast(), p.Addr().IsLoopback(), p.Addr().IsUnspecified():
			return fmt.Sprintf("%q is not an address an interface can have.", v)
		}
		for _, s := range seen {
			if s.Overlaps(p) {
				return fmt.Sprintf("%s and %s overlap. The switch takes one address per subnet.", s, p)
			}
		}
		seen = append(seen, p)
	}
	return ""
}

// ModifyPlan keeps the spelling in the state when only that differs.
func (r *vlanInterfaceIPv6Resource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state vlanInterfaceIPv6Model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if _, complete := setStrings(plan.Addresses); resp.Diagnostics.HasError() || !complete || !known(state.Addresses) {
		return
	}
	if sameAddresses(addressList(plan.Addresses), addressList(state.Addresses)) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("addresses"), state.Addresses)...)
	}
}

func addressList(s types.Set) []string {
	vals, _ := setStrings(s)
	out := make([]string, 0, len(vals))
	for v := range vals {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func sviContext(vlan int64) string { return "interface vlan " + strconv.FormatInt(vlan, 10) }

func (r *vlanInterfaceIPv6Resource) current(ctx context.Context, vlan int64) (s IPv6Settings, exists bool, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return s, false, err
	}
	_, exists = rc.Interfaces["vlan "+strconv.FormatInt(vlan, 10)]
	return ParseIPv6Settings(rc.LinesIn(sviContext(vlan))), exists, nil
}

// fill sets the model to what the switch has, keeping the model's spelling.
func (m *vlanInterfaceIPv6Model) fill(ctx context.Context, s IPv6Settings, diags *diag.Diagnostics) {
	addrs := map[string]bool{}
	for _, a := range respell(s.Addresses, addressList(m.Addresses)) {
		addrs[a] = true
	}
	m.ID = types.StringValue(fmt.Sprintf("vlan %d", m.VLANID.ValueInt64()))
	m.Enabled = types.BoolValue(s.Enabled)
	m.RouterAdv = types.BoolValue(!s.SuppressRA)
	m.Addresses = setOf(ctx, addrs, diags)
}

// change sends what turns cur into want, unless that would cut the session.
func (r *vlanInterfaceIPv6Resource) change(ctx context.Context, vlan int64, cur, want IPv6Settings, diags *diag.Diagnostics) {
	cmds, removed := ipv6Commands(cur, want)
	if len(cmds) == 0 {
		return
	}
	peer, err := r.client.PeerIP(ctx)
	if err != nil {
		diags.AddError("Cannot connect", err.Error())
		return
	}
	if carriesPeer(peer, removed, !want.Enabled && len(want.Addresses) == 0) {
		diags.AddError("Refusing to change the management address",
			fmt.Sprintf("%s is the address this provider reaches the switch by. Changing or removing it would cut the connection "+
				"half-way through. Connect by another address for that; to stop managing it, use `tofu state rm`.", peer))
		return
	}
	if err := r.client.Configure(ctx, []string{sviContext(vlan)}, cmds); err != nil {
		diags.AddError("Cannot configure IPv6 on the VLAN interface", err.Error())
	}
}

// apply makes the switch match m and reads the result back into it.
func (r *vlanInterfaceIPv6Resource) apply(ctx context.Context, m *vlanInterfaceIPv6Model, cur IPv6Settings, diags *diag.Diagnostics) {
	vlan := m.VLANID.ValueInt64()
	want := IPv6Settings{Enabled: cur.Enabled, SuppressRA: cur.SuppressRA, Addresses: addressList(m.Addresses)}
	if known(m.Enabled) {
		want.Enabled = m.Enabled.ValueBool()
	}
	if known(m.RouterAdv) {
		want.SuppressRA = !m.RouterAdv.ValueBool()
	}
	r.change(ctx, vlan, cur, want, diags)
	if diags.HasError() {
		return
	}
	got, exists, err := r.current(ctx, vlan)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	if !exists {
		diags.AddError("VLAN interface does not exist",
			fmt.Sprintf("The switch has no `%s`, and nothing here creates it. Set an address or `enabled = true`.", sviContext(vlan)))
		return
	}
	if got.Enabled != want.Enabled || got.SuppressRA != want.SuppressRA || !sameAddresses(got.Addresses, want.Addresses) {
		diags.AddError("IPv6 settings not applied", fmt.Sprintf("%s has %+v after setting %+v.", sviContext(vlan), got, want))
		return
	}
	m.fill(ctx, got, diags)
}

func (r *vlanInterfaceIPv6Resource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m vlanInterfaceIPv6Model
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
	cur := ParseIPv6Settings(rc.LinesIn(sviContext(vlan)))
	// The plan could not show that these would go.
	if _, removed := ipv6Commands(cur, IPv6Settings{Addresses: addressList(m.Addresses)}); len(removed) > 0 {
		resp.Diagnostics.AddError("VLAN interface already has IPv6 addresses",
			fmt.Sprintf("%s has %s, not listed in `addresses`. Import it instead.", sviContext(vlan), strings.Join(removed, ", ")))
		return
	}
	r.apply(ctx, &m, cur, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *vlanInterfaceIPv6Resource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m vlanInterfaceIPv6Model
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, exists, err := r.current(ctx, m.VLANID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !exists {
		resp.State.RemoveResource(ctx)
		return
	}
	m.fill(ctx, s, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *vlanInterfaceIPv6Resource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m vlanInterfaceIPv6Model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cur, _, err := r.current(ctx, m.VLANID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	r.apply(ctx, &m, cur, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *vlanInterfaceIPv6Resource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m vlanInterfaceIPv6Model
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	vlan := m.VLANID.ValueInt64()
	cur, exists, err := r.current(ctx, vlan)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !exists {
		return
	}
	r.change(ctx, vlan, cur, IPv6Settings{}, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		removeEmptyVLANInterface(ctx, r.client, vlan, &resp.Diagnostics)
	}
}

// removeEmptyVLANInterface removes `interface vlan N` if nothing is set on
// it any more. The IPv4 and the IPv6 resource share the interface, and
// whichever goes last takes it along. VLAN 1's is always there.
func removeEmptyVLANInterface(ctx context.Context, client *cli.Client, vlan int64, diags *diag.Diagnostics) {
	rc, err := client.RunningConfig(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	if _, ok := rc.Interfaces["vlan "+strconv.FormatInt(vlan, 10)]; !ok || vlan == 1 || len(rc.LinesIn(sviContext(vlan))) > 0 {
		return
	}
	if err := client.Configure(ctx, nil, []string{"no " + sviContext(vlan)}); err != nil {
		diags.AddError("Cannot delete VLAN interface", err.Error())
	}
}

func (r *vlanInterfaceIPv6Resource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.Atoi(req.ID)
	if err != nil || n < 1 || n > 4094 {
		resp.Diagnostics.AddError("Invalid import id", "Expected a VLAN id.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("vlan_id"), int64(n))...)
}
