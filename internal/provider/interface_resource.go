package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var (
	_ resource.ResourceWithConfigure   = (*interfaceResource)(nil)
	_ resource.ResourceWithImportState = (*interfaceResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*interfaceResource)(nil)
)

// Defaults the switch applies when a line is absent from the running-config.
const (
	defaultMode = "hybrid"
	defaultVLAN = 1
)

type interfaceResource struct{ client *cli.Client }

func newInterfaceResource() resource.Resource { return &interfaceResource{} }

type interfaceModel struct {
	ID                  types.String `tfsdk:"id"`
	Name                types.String `tfsdk:"name"`
	Description         types.String `tfsdk:"description"`
	Mode                types.String `tfsdk:"mode"`
	AccessVLAN          types.Int64  `tfsdk:"access_vlan"`
	NativeVLAN          types.Int64  `tfsdk:"native_vlan"`
	TrunkAllowedVLANs   types.Set    `tfsdk:"trunk_allowed_vlans"`
	TrunkAllowedAll     types.Bool   `tfsdk:"trunk_allowed_all"`
	HybridUntaggedVLANs types.Set    `tfsdk:"hybrid_untagged_vlans"`
	HybridTaggedVLANs   types.Set    `tfsdk:"hybrid_tagged_vlans"`
	MTU                 types.Int64  `tfsdk:"mtu"`
	Shutdown            types.Bool   `tfsdk:"shutdown"`
	Negotiation         types.Bool   `tfsdk:"negotiation"`
	SpeedDuplex         types.String `tfsdk:"speed_duplex"`
	IPACLIn             types.String `tfsdk:"ip_acl_in"`
	IPACLOut            types.String `tfsdk:"ip_acl_out"`
	MACACLIn            types.String `tfsdk:"mac_acl_in"`
	MACACLOut           types.String `tfsdk:"mac_acl_out"`
	FlowControl         types.Bool   `tfsdk:"flow_control"`
	RateLimitInput      types.Int64  `tfsdk:"rate_limit_input"`
	RateLimitOutput     types.Int64  `tfsdk:"rate_limit_output"`
	LinkTraps           types.Bool   `tfsdk:"link_traps"`
	StormBroadcast      types.Int64  `tfsdk:"storm_control_broadcast"`
	StormMulticast      types.Int64  `tfsdk:"storm_control_multicast"`
	StormUnknownUnicast types.Int64  `tfsdk:"storm_control_unknown_unicast"`
	STPEdgePort         types.String `tfsdk:"stp_edge_port"`
	STPBPDUGuard        types.Bool   `tfsdk:"stp_bpdu_guard"`
	STPRootGuard        types.Bool   `tfsdk:"stp_root_guard"`
	STPEnabled          types.Bool   `tfsdk:"stp_enabled"`
	STPPathCost         types.Int64  `tfsdk:"stp_path_cost"`
	STPPortPriority     types.Int64  `tfsdk:"stp_port_priority"`
	STPLinkType         types.String `tfsdk:"stp_link_type"`
	LLDP                types.String `tfsdk:"lldp"`
	LLDPNotification    types.Bool   `tfsdk:"lldp_notification"`
	LLDPTLVsDisabled    types.Set    `tfsdk:"lldp_tlvs_disabled"`
	CapabilitiesOn      types.Set    `tfsdk:"capabilities_enabled"`
	CapabilitiesOff     types.Set    `tfsdk:"capabilities_disabled"`
	DHCPSnoopingTrust   types.Bool   `tfsdk:"dhcp_snooping_trust"`
	DHCPSnoopingMax     types.Int64  `tfsdk:"dhcp_snooping_max_clients"`
	PortSecurity        types.Bool   `tfsdk:"port_security"`
	PortSecurityMaxMAC  types.Int64  `tfsdk:"port_security_max_mac"`
	PortSecurityAction  types.String `tfsdk:"port_security_action"`
	LoopbackDetection   types.Bool   `tfsdk:"loopback_detection"`
	PowerSave           types.Bool   `tfsdk:"power_save"`

	// See interface_extras.go.
	QoSTrustMode       types.String `tfsdk:"qos_trust_mode"`
	DefaultPriority    types.Int64  `tfsdk:"default_priority"`
	QueueMode          types.String `tfsdk:"queue_mode"`
	QueueWeights       types.List   `tfsdk:"queue_weights"`
	VoiceVLANMode      types.String `tfsdk:"voice_vlan_mode"`
	VoiceVLANRuleOUI   types.Bool   `tfsdk:"voice_vlan_rule_oui"`
	VoiceVLANRuleLLDP  types.Bool   `tfsdk:"voice_vlan_rule_lldp"`
	VoiceVLANSecurity  types.Bool   `tfsdk:"voice_vlan_security"`
	VoiceVLANCoS       types.Int64  `tfsdk:"voice_vlan_cos"`
	ARPInspectionTrust types.Bool   `tfsdk:"arp_inspection_trust"`
	ARPInspectionRate  types.Int64  `tfsdk:"arp_inspection_rate_limit"`
	IPSourceGuard      types.String `tfsdk:"ip_source_guard"`
	IPSourceTable      types.String `tfsdk:"ip_source_guard_table"`
	IPSourceMaxACL     types.Int64  `tfsdk:"ip_source_guard_max_acl_bindings"`
	IPSourceMaxMAC     types.Int64  `tfsdk:"ip_source_guard_max_mac_bindings"`
	IPv6SourceGuard    types.Bool   `tfsdk:"ipv6_source_guard"`
	IPv6SourceMax      types.Int64  `tfsdk:"ipv6_source_guard_max_bindings"`
	QoSCoSDSCP         types.Map    `tfsdk:"qos_cos_dscp"`
	QoSDSCPMutation    types.Map    `tfsdk:"qos_dscp_mutation"`
	QoSDSCPCoS         types.Map    `tfsdk:"qos_dscp_cos"`
	QoSDropPrecedence  types.Map    `tfsdk:"qos_default_drop_precedence"`
	QoSIPPortDSCP      types.Map    `tfsdk:"qos_ip_port_dscp"`
	QoSIPPrecDSCP      types.List   `tfsdk:"qos_ip_prec_dscp"`
}

func (r *interfaceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_interface"
}

func (r *interfaceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keepS := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	keepI := []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}
	keepB := []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}
	vlanSet := func(description string) schema.SetAttribute {
		return schema.SetAttribute{
			ElementType: types.Int64Type,
			Optional:    true,
			Computed:    true,
			Description: description,
			Validators: []validator.Set{
				setvalidator.ValueInt64sAre(int64validator.Between(1, 4094)),
			},
			PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
		}
	}

	resp.Schema = schema.Schema{
		Description: "Settings of an existing Ethernet port or port-channel. The port itself cannot be created or deleted: " +
			"creating this resource adopts the port, destroying it leaves the switch untouched. " +
			"An argument that is not set is not managed; its current value is only read. " +
			"VLAN arguments belong to one port mode each and are rejected in the others. " +
			"Every VLAN referenced must exist: the switch would otherwise create it silently. " +
			"On the tested switch these arguments were only configured on ports without link, " +
			"and their effect on traffic was not observed: access list bindings, port security, the QoS and queue arguments, " +
			"the voice VLAN, ARP inspection and source guard arguments, storm control and rate limits. " +
			"Import with the port name, e.g. `1/5`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: keepS,
			},
			"name": schema.StringAttribute{
				Required: true,
				Description: "Port as unit/port, e.g. `1/5`, or a port-channel, e.g. `port-channel 6` " +
					"(which must exist: see fs3900_port_channel). A port-channel's settings apply to its member ports, " +
					"and the switch shows them there; they can only be read back while it has members. " +
					"Do not manage the same settings on a member port.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(ifaceNameRE, "must look like 1/5 or \"port-channel 6\""),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Port description. Set to \"\" to remove it.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile(`^(\S(.{0,62}\S)?)?$`), "must be at most 64 characters on one line, without leading or trailing spaces"),
				},
				PlanModifiers: keepS,
			},
			"mode": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "VLAN mode: `access`, `trunk` or `hybrid` (the switch default). The port keeps its untagged VLAN " +
					"across a mode change, but the switch discards the tagged memberships of the mode being left.",
				Validators:    []validator.String{stringvalidator.OneOf("access", "trunk", "hybrid")},
				PlanModifiers: keepS,
			},
			"access_vlan": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "The port's VLAN in access mode. Reads 1 in other modes.",
				Validators:    []validator.Int64{int64validator.Between(1, 4094)},
				PlanModifiers: keepI,
			},
			"native_vlan": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Untagged VLAN of the port: the native VLAN in trunk mode, the PVID in hybrid mode. Reads 1 in access mode.",
				Validators:    []validator.Int64{int64validator.Between(1, 4094)},
				PlanModifiers: keepI,
			},
			"trunk_allowed_vlans": vlanSet("Tagged VLANs carried in trunk mode, managed exactly: ids are added and removed to match. " +
				"Do not list the native VLAN; it is always carried, untagged. Empty in other modes."),
			"trunk_allowed_all": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Description: "Carry every VLAN on the trunk (`switchport trunk allowed vlan all`). While this is on the switch " +
					"ignores additions and removals, so trunk_allowed_vlans must be empty or unset.",
				PlanModifiers: keepB,
			},
			"hybrid_untagged_vlans": vlanSet("VLANs the port is an untagged member of in hybrid mode, managed exactly. " +
				"A hybrid port is an untagged member of VLAN 1 unless that is removed. Empty in other modes."),
			"hybrid_tagged_vlans": vlanSet("VLANs the port is a tagged member of in hybrid mode, managed exactly. Empty in other modes."),
			"mtu": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Port MTU (`switchport mtu`). Set to 0 for the switch default.",
				Validators:    []validator.Int64{int64validator.Any(int64validator.OneOf(0), int64validator.Between(1500, 9216))},
				PlanModifiers: keepI,
			},
			"shutdown": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Administratively disable the port.",
				PlanModifiers: keepB,
			},
			"negotiation": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Speed/duplex auto-negotiation.",
				PlanModifiers: keepB,
			},
			"speed_duplex": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "Forced speed and duplex, used when negotiation is off: `10half`, `10full`, `100half`, `100full`, `1000full` or `10gfull`. " +
					"\"\" is the switch default, which it does not print (100full on copper ports); set \"\" rather than the default value. " +
					"The switch refuses 1000full on copper ports.",
				Validators:    []validator.String{stringvalidator.OneOf("", "10half", "10full", "100half", "100full", "1000full", "10gfull")},
				PlanModifiers: keepS,
			},
			"ip_acl_in": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Name of the IP access list (`fs3900_acl`) filtering packets received on the port; \"\" is none. The switch refuses a list that does not exist, and deleting a list removes its bindings.",
				PlanModifiers: keepS,
			},
			"ip_acl_out": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Name of the IP access list filtering packets sent from the port; \"\" is none.",
				PlanModifiers: keepS,
			},
			"mac_acl_in": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Name of the MAC access list (`fs3900_acl` of type `mac`) filtering frames received on the port; \"\" is none.",
				PlanModifiers: keepS,
			},
			"mac_acl_out": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Name of the MAC access list filtering frames sent from the port; \"\" is none.",
				PlanModifiers: keepS,
			},
			"flow_control": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Flow control (`flowcontrol`).",
				PlanModifiers: keepB,
			},
			"rate_limit_input": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Ingress rate limit in kbit/s (`rate-limit input`), 0 for none.",
				Validators:    []validator.Int64{int64validator.Any(int64validator.OneOf(0), int64validator.Between(64, 10000000))},
				PlanModifiers: keepI,
			},
			"rate_limit_output": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Egress rate limit in kbit/s (`rate-limit output`), 0 for none.",
				Validators:    []validator.Int64{int64validator.Any(int64validator.OneOf(0), int64validator.Between(64, 10000000))},
				PlanModifiers: keepI,
			},
			"link_traps": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Send SNMP link-up/link-down traps for this port (`snmp-server enable port-traps link-up-down`). On by default.",
				PlanModifiers: keepB,
			},
			"storm_control_broadcast": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Broadcast storm control threshold in packets per second, 0 for off.",
				Validators:    []validator.Int64{int64validator.AtLeast(0)},
				PlanModifiers: keepI,
			},
			"storm_control_multicast": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Multicast storm control threshold in packets per second, 0 for off.",
				Validators:    []validator.Int64{int64validator.AtLeast(0)},
				PlanModifiers: keepI,
			},
			"storm_control_unknown_unicast": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Unknown-unicast storm control threshold in packets per second, 0 for off.",
				Validators:    []validator.Int64{int64validator.AtLeast(0)},
				PlanModifiers: keepI,
			},
			"stp_edge_port": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Spanning-tree edge port (no bridge behind it, so it forwards at once): `auto` (the default, detected), `on` or `off`.",
				Validators:    []validator.String{stringvalidator.OneOf("auto", "on", "off")},
				PlanModifiers: keepS,
			},
			"stp_bpdu_guard": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Shut the port down when a BPDU arrives on it (`spanning-tree edgeport bpdu-guard`).",
				PlanModifiers: keepB,
			},
			"stp_enabled": schema.BoolAttribute{
				Optional: true, Computed: true,
				Description:   "Run spanning tree on this port (`spanning-tree port enable|disable`). On by default.",
				PlanModifiers: keepB,
			},
			"stp_path_cost": schema.Int64Attribute{
				Optional: true, Computed: true,
				Description:   "Spanning tree path cost (`spanning-tree path-cost`), 1-200000000; 0 lets the switch derive it from the link speed.",
				Validators:    []validator.Int64{int64validator.Between(0, 200000000)},
				PlanModifiers: keepI,
			},
			"stp_port_priority": schema.Int64Attribute{
				Optional: true, Computed: true,
				Description:   "Spanning tree port priority (`spanning-tree port-priority`), 0-240 in steps of 16. Default 128.",
				Validators:    []validator.Int64{int64validator.OneOf(0, 16, 32, 48, 64, 80, 96, 112, 128, 144, 160, 176, 192, 208, 224, 240)},
				PlanModifiers: keepI,
			},
			"stp_link_type": schema.StringAttribute{
				Optional: true, Computed: true,
				Description:   "Spanning tree link type: `auto` (default), `point-to-point` or `shared`.",
				Validators:    []validator.String{stringvalidator.OneOf("auto", "point-to-point", "shared")},
				PlanModifiers: keepS,
			},
			"lldp": schema.StringAttribute{
				Optional: true, Computed: true,
				Description:   "LLDP on this port: `txrx` (default), `rxonly`, `txonly` or `disabled`.",
				Validators:    []validator.String{stringvalidator.OneOf("txrx", "rxonly", "txonly", "disabled")},
				PlanModifiers: keepS,
			},
			"lldp_notification": schema.BoolAttribute{
				Optional: true, Computed: true,
				Description:   "Send SNMP notifications about LLDP changes on this port (`lldp notification`). On by default.",
				PlanModifiers: keepB,
			},
			"lldp_tlvs_disabled": wordSet("LLDP TLVs this port does not send, each as `<class> <name>` the way the switch prints them after `no lldp tlv`, "+
				"e.g. `basic system-name`, `med med-cap`, `8023-org-specific max-frame-size`. Managed exactly. "+
				"Some TLVs go together: turning `med med-cap` off also turns `med ext-power` off, so list both.",
				regexp.MustCompile(`^(basic|med|8021-org-specific|8023-org-specific) [a-z0-9-]+$`)),
			"capabilities_enabled": wordSet("Advertised capabilities switched on beyond the port's defaults, as the switch prints them after `capabilities` "+
				"(on a 1G copper port: `flowcontrol`, `symmetric`). Managed exactly. A capability that is on by default is accepted but never printed, "+
				"so listing one fails the apply.", capabilityRE),
			"capabilities_disabled": wordSet("Advertised capabilities switched off, as printed after `no capabilities` "+
				"(on a 1G copper port: `10half`, `10full`, `100half`, `100full`, `1000full`). Managed exactly.", capabilityRE),
			"dhcp_snooping_trust": schema.BoolAttribute{
				Optional: true, Computed: true,
				Description:   "Trust DHCP server replies arriving on this port (`dhcp snooping trust`). Set it on uplinks towards the DHCP server before turning DHCP snooping on for a VLAN.",
				PlanModifiers: keepB,
			},
			"dhcp_snooping_max_clients": schema.Int64Attribute{
				Optional: true, Computed: true,
				Description:   "Most DHCP clients snooping accepts on this port (`dhcp snooping max-number`), 1-32; 0 is the switch default.",
				Validators:    []validator.Int64{int64validator.Between(0, 32)},
				PlanModifiers: keepI,
			},
			"stp_root_guard": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Never accept a root bridge through this port (`spanning-tree guard root`).",
				PlanModifiers: keepB,
			},
			"port_security": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Port security: limit the MAC addresses learned on the port (`port security`).",
				PlanModifiers: keepB,
			},
			"port_security_max_mac": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "Most MAC addresses port security lets the port learn, 0 for the switch default.",
				Validators:    []validator.Int64{int64validator.Between(0, 1024)},
				PlanModifiers: keepI,
			},
			"port_security_action": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "What a port security violation does: `shutdown`, `trap`, `trap-and-shutdown`, or \"\" for the switch default.",
				Validators:    []validator.String{stringvalidator.OneOf("", "shutdown", "trap", "trap-and-shutdown")},
				PlanModifiers: keepS,
			},
			"loopback_detection": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Take part in loopback detection (`loopback-detect enable`); needs fs3900_loopback_detection enabled too.",
				PlanModifiers: keepB,
			},
			"power_save": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Energy saving on copper ports (`power-save`).",
				PlanModifiers: keepB,
			},
		},
	}
	for name, a := range extrasSchema() {
		resp.Schema.Attributes[name] = a
	}
}

func (r *interfaceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// ModifyPlan accounts for side effects of changing the port mode: the switch
// carries the port's untagged VLAN over under the new mode's name and
// discards the memberships of the mode being left. VLAN attributes the
// configuration does not set therefore cannot keep their prior value.
func (r *interfaceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return // create or destroy
	}
	var state, plan, config interfaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || plan.Mode.IsUnknown() || plan.Mode.Equal(state.Mode) {
		return
	}
	unknownSet := types.SetUnknown(types.Int64Type)
	if config.AccessVLAN.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("access_vlan"), types.Int64Unknown())...)
	}
	if config.NativeVLAN.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("native_vlan"), types.Int64Unknown())...)
	}
	if config.TrunkAllowedVLANs.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("trunk_allowed_vlans"), unknownSet)...)
	}
	if config.TrunkAllowedAll.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("trunk_allowed_all"), types.BoolUnknown())...)
	}
	if config.HybridUntaggedVLANs.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("hybrid_untagged_vlans"), unknownSet)...)
	}
	if config.HybridTaggedVLANs.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("hybrid_tagged_vlans"), unknownSet)...)
	}
}

// portState is the provider's view of a port with defaults filled in.
type portState struct {
	x           cli.PortExtras // QoS, voice VLAN, ARP inspection, source guard
	description string
	mode        string
	// pvid is the port's untagged VLAN. The switch has one per port and
	// shows it as the access VLAN, the trunk native VLAN or the hybrid
	// PVID depending on the mode.
	pvid            int64
	trunk           []int // tagged members in trunk mode
	trunkAll        bool
	hybridUntagged  []int
	hybridTagged    []int
	mtu             int64
	shutdown        bool
	negotiation     bool
	speedDuplex     string
	aclIn, aclOut   string
	macIn, macOut   string
	flowControl     bool
	rateIn, rateOut int64
	linkTraps       bool
	edgePort        string // "auto", "on", "off"
	bpduGuard       bool
	rootGuard       bool
	stpEnabled      bool
	stpCost         int64
	stpPriority     int64
	stpLinkType     string
	lldp            string
	lldpNotify      bool
	lldpTLVsOff     []string
	capsOn, capsOff []string
	dhcpTrust       bool
	dhcpMax         int64
	portSecurity    bool
	psMaxMAC        int64
	psAction        string
	loopbackDetect  bool
	storm           map[string]int64 // by traffic type, absent = off
	powerSave       bool
}

var ifaceNameRE = regexp.MustCompile(`^([0-9]+/[0-9]+|port-channel [0-9]+)$`)

// ifaceKey turns a resource name ("1/5", "port-channel 6") into the
// interface name the switch uses.
func ifaceKey(name string) string {
	if strings.HasPrefix(name, "port-channel ") {
		return name
	}
	return "ethernet " + name
}

func (r *interfaceResource) current(ctx context.Context, name string) (*portState, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, err
	}
	ifc, ok := rc.Interfaces[ifaceKey(name)]
	if !ok {
		return nil, nil
	}
	// The switch prints a port-channel's settings on its member ports and
	// leaves the port-channel's own block empty. Members always agree, so
	// read the first one.
	if id, isChannel := strings.CutPrefix(name, "port-channel "); isChannel {
		n, _ := strconv.Atoi(id)
		if members := rc.ChannelMembers(n); len(members) > 0 {
			ifc = rc.Interfaces["ethernet "+members[0]]
		}
	}
	s := &portState{
		mode:        defaultMode,
		pvid:        defaultVLAN,
		shutdown:    ifc.Shutdown,
		negotiation: !ifc.NoNegotiation,
		powerSave:   ifc.PowerSave,
		flowControl: ifc.FlowControl,
		rateIn:      int64(ifc.RateLimitInput),
		rateOut:     int64(ifc.RateLimitOutput),
		linkTraps:   !ifc.NoLinkTraps,
		storm:       map[string]int64{},
		edgePort:    "auto",
		bpduGuard:   ifc.STPBPDUGuard,
		rootGuard:   ifc.STPRootGuard,

		portSecurity:   ifc.PortSecurity,
		psMaxMAC:       int64(ifc.PortSecurityMaxMAC),
		psAction:       ifc.PortSecurityAction,
		loopbackDetect: ifc.LoopbackDetect,
		aclIn:          ifc.IPACLIn,
		aclOut:         ifc.IPACLOut,
		macIn:          ifc.MACACLIn,
		macOut:         ifc.MACACLOut,
	}
	if ifc.STPEdgePort != "" {
		s.edgePort = ifc.STPEdgePort
	}
	s.stpEnabled, s.stpCost, s.stpPriority, s.stpLinkType, s.lldp = !ifc.STPDisabled, int64(ifc.STPPathCost), 128, "auto", "txrx"
	if ifc.STPPortPriority != nil {
		s.stpPriority = int64(*ifc.STPPortPriority)
	}
	if ifc.STPLinkType != "" {
		s.stpLinkType = ifc.STPLinkType
	}
	if ifc.LLDPMode != "" {
		s.lldp = ifc.LLDPMode
	}
	s.dhcpTrust, s.dhcpMax = ifc.DHCPSnoopTrust, int64(ifc.DHCPSnoopMaxNum)
	s.x = cli.ParsePortExtras(ifc.Lines)
	s.lldpNotify, s.lldpTLVsOff, s.capsOn, s.capsOff = !ifc.LLDPNoNotification, ifc.LLDPTLVsOff, ifc.CapabilitiesOn, ifc.CapabilitiesOff
	for kind, pps := range ifc.StormControl {
		s.storm[kind] = int64(pps)
	}
	if ifc.SpeedDuplex != nil {
		s.speedDuplex = *ifc.SpeedDuplex
	}
	if ifc.Description != nil {
		s.description = *ifc.Description
	}
	if ifc.Mode != nil {
		s.mode = *ifc.Mode
	}
	if ifc.MTU != nil {
		s.mtu = int64(*ifc.MTU)
	}
	switch s.mode {
	case "access":
		if ifc.AccessVLAN != nil {
			s.pvid = int64(*ifc.AccessVLAN)
		}
	case "trunk":
		if ifc.NativeVLAN != nil {
			s.pvid = int64(*ifc.NativeVLAN)
		}
		s.trunk, s.trunkAll = ifc.TrunkAllowedVLANs, ifc.TrunkAllowedAll
	case "hybrid":
		if ifc.HybridPVID != nil {
			s.pvid = int64(*ifc.HybridPVID)
		}
		s.hybridTagged = ifc.HybridTaggedVLANs
		s.hybridUntagged = ifc.HybridUntaggedVLANs
		// Untagged membership of VLAN 1 is the default and is not
		// printed; the switch prints `... remove 1` when it is gone.
		if !contains(ifc.HybridRemovedVLANs, 1) && !contains(s.hybridTagged, 1) && !contains(s.hybridUntagged, 1) {
			s.hybridUntagged = append([]int{1}, s.hybridUntagged...)
		}
	}
	return s, nil
}

func contains(ids []int, id int) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

func (s *portState) toModel(ctx context.Context, name string, diags *diag.Diagnostics) interfaceModel {
	words := func(vals []string) types.Set {
		if vals == nil {
			vals = []string{}
		}
		out, d := types.SetValueFrom(ctx, types.StringType, vals)
		diags.Append(d...)
		return out
	}
	set := func(ids []int) types.Set {
		v := make([]int64, len(ids))
		for i, id := range ids {
			v[i] = int64(id)
		}
		out, d := types.SetValueFrom(ctx, types.Int64Type, v)
		diags.Append(d...)
		return out
	}
	access, native := int64(defaultVLAN), int64(defaultVLAN)
	if s.mode == "access" {
		access = s.pvid
	} else {
		native = s.pvid
	}
	m := interfaceModel{
		ID:                  types.StringValue(ifaceKey(name)),
		Name:                types.StringValue(name),
		Description:         types.StringValue(s.description),
		Mode:                types.StringValue(s.mode),
		AccessVLAN:          types.Int64Value(access),
		NativeVLAN:          types.Int64Value(native),
		TrunkAllowedVLANs:   set(s.trunk),
		TrunkAllowedAll:     types.BoolValue(s.trunkAll),
		HybridUntaggedVLANs: set(s.hybridUntagged),
		HybridTaggedVLANs:   set(s.hybridTagged),
		MTU:                 types.Int64Value(s.mtu),
		Shutdown:            types.BoolValue(s.shutdown),
		Negotiation:         types.BoolValue(s.negotiation),
		SpeedDuplex:         types.StringValue(s.speedDuplex),
		IPACLIn:             types.StringValue(s.aclIn),
		IPACLOut:            types.StringValue(s.aclOut),
		MACACLIn:            types.StringValue(s.macIn),
		MACACLOut:           types.StringValue(s.macOut),
		FlowControl:         types.BoolValue(s.flowControl),
		RateLimitInput:      types.Int64Value(s.rateIn),
		RateLimitOutput:     types.Int64Value(s.rateOut),
		LinkTraps:           types.BoolValue(s.linkTraps),
		STPEdgePort:         types.StringValue(s.edgePort),
		STPBPDUGuard:        types.BoolValue(s.bpduGuard),
		STPRootGuard:        types.BoolValue(s.rootGuard),
		STPEnabled:          types.BoolValue(s.stpEnabled),
		STPPathCost:         types.Int64Value(s.stpCost),
		STPPortPriority:     types.Int64Value(s.stpPriority),
		STPLinkType:         types.StringValue(s.stpLinkType),
		LLDP:                types.StringValue(s.lldp),
		LLDPNotification:    types.BoolValue(s.lldpNotify),
		LLDPTLVsDisabled:    words(s.lldpTLVsOff),
		CapabilitiesOn:      words(s.capsOn),
		CapabilitiesOff:     words(s.capsOff),
		DHCPSnoopingTrust:   types.BoolValue(s.dhcpTrust),
		DHCPSnoopingMax:     types.Int64Value(s.dhcpMax),
		PortSecurity:        types.BoolValue(s.portSecurity),
		PortSecurityMaxMAC:  types.Int64Value(s.psMaxMAC),
		PortSecurityAction:  types.StringValue(s.psAction),
		LoopbackDetection:   types.BoolValue(s.loopbackDetect),
		StormBroadcast:      types.Int64Value(s.storm["broadcast"]),
		StormMulticast:      types.Int64Value(s.storm["multicast"]),
		StormUnknownUnicast: types.Int64Value(s.storm["unknown-unicast"]),
		PowerSave:           types.BoolValue(s.powerSave),
	}
	fillExtras(ctx, s.x, &m, diags)
	return m
}

var capabilityRE = regexp.MustCompile(`^(10half|10full|100half|100full|1000full|flowcontrol|symmetric)$`)

// wordSet is a set of words the switch prints, managed exactly.
func wordSet(description string, re *regexp.Regexp) schema.SetAttribute {
	return schema.SetAttribute{
		ElementType: types.StringType,
		Optional:    true, Computed: true,
		Description:   description,
		Validators:    []validator.Set{setvalidator.ValueStringsAre(stringvalidator.RegexMatches(re, "must be written as the switch prints it"))},
		PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
	}
}

func known(v interface {
	IsNull() bool
	IsUnknown() bool
}) bool {
	return !v.IsNull() && !v.IsUnknown()
}

func wantedIDs(ctx context.Context, set types.Set, diags *diag.Diagnostics) map[int]bool {
	var ids []int64
	diags.Append(set.ElementsAs(ctx, &ids, false)...)
	out := map[int]bool{}
	for _, id := range ids {
		out[int(id)] = true
	}
	return out
}

func sortedKeys(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

func (s *portState) finalMode(plan *interfaceModel) string {
	if known(plan.Mode) {
		return plan.Mode.ValueString()
	}
	return s.mode
}

// baseCommands returns the CLI lines for everything except VLAN membership
// lists, which memberCommands handles once these have taken effect. Unknown
// (unmanaged) plan values produce nothing.
func (s *portState) baseCommands(ctx context.Context, plan *interfaceModel, diags *diag.Diagnostics) []string {
	var cmds []string
	onOff := func(want types.Bool, have bool, cmd string) {
		if !known(want) || want.ValueBool() == have {
			return
		}
		if want.ValueBool() {
			cmds = append(cmds, cmd)
		} else {
			cmds = append(cmds, "no "+cmd)
		}
	}

	if known(plan.Description) && plan.Description.ValueString() != s.description {
		if d := plan.Description.ValueString(); d == "" {
			cmds = append(cmds, "no description")
		} else {
			cmds = append(cmds, "description "+d)
		}
	}
	onOff(plan.Negotiation, s.negotiation, "negotiation")
	if known(plan.SpeedDuplex) && plan.SpeedDuplex.ValueString() != s.speedDuplex {
		if v := plan.SpeedDuplex.ValueString(); v == "" {
			cmds = append(cmds, "no speed-duplex")
		} else {
			cmds = append(cmds, "speed-duplex "+v)
		}
	}
	acl := func(want types.String, have, proto, dir string) {
		if !known(want) || want.ValueString() == have {
			return
		}
		if v := want.ValueString(); v != "" {
			// Binding replaces whatever list was bound in that direction.
			cmds = append(cmds, proto+" service-acl "+v+" "+dir)
		} else {
			cmds = append(cmds, "no "+proto+" service-acl "+have+" "+dir)
		}
	}
	acl(plan.IPACLIn, s.aclIn, "ip", "in")
	acl(plan.IPACLOut, s.aclOut, "ip", "out")
	acl(plan.MACACLIn, s.macIn, "mac", "in")
	acl(plan.MACACLOut, s.macOut, "mac", "out")
	onOff(plan.FlowControl, s.flowControl, "flowcontrol")
	onOff(plan.LinkTraps, s.linkTraps, "snmp-server enable port-traps link-up-down")
	if known(plan.STPEdgePort) && plan.STPEdgePort.ValueString() != s.edgePort {
		cmds = append(cmds, map[string]string{
			"auto": "spanning-tree edgeport auto",
			"on":   "spanning-tree edgeport",
			"off":  "no spanning-tree edgeport",
		}[plan.STPEdgePort.ValueString()])
	}
	onOff(plan.STPBPDUGuard, s.bpduGuard, "spanning-tree edgeport bpdu-guard")
	onOff(plan.STPRootGuard, s.rootGuard, "spanning-tree guard root")
	// rate sets `<cmd> <n>`, or `no <cmd>` for 0.
	rate := func(want types.Int64, have int64, cmd, arg string) {
		if !known(want) || want.ValueInt64() == have {
			return
		}
		if n := want.ValueInt64(); n == 0 {
			cmds = append(cmds, "no "+cmd)
		} else {
			cmds = append(cmds, fmt.Sprintf("%s %s%d", cmd, arg, n))
		}
	}
	rate(plan.RateLimitInput, s.rateIn, "rate-limit input", "")
	rate(plan.RateLimitOutput, s.rateOut, "rate-limit output", "")
	rate(plan.StormBroadcast, s.storm["broadcast"], "storm-control broadcast", "packet-rate ")
	rate(plan.StormMulticast, s.storm["multicast"], "storm-control multicast", "packet-rate ")
	rate(plan.StormUnknownUnicast, s.storm["unknown-unicast"], "storm-control unknown-unicast", "packet-rate ")
	onOff(plan.LoopbackDetection, s.loopbackDetect, "loopback-detect enable")
	rate(plan.PortSecurityMaxMAC, s.psMaxMAC, "port security max-mac-count", "")
	rate(plan.STPPathCost, s.stpCost, "spanning-tree path-cost", "")
	rate(plan.DHCPSnoopingMax, s.dhcpMax, "dhcp snooping max-number", "")
	onOff(plan.DHCPSnoopingTrust, s.dhcpTrust, "dhcp snooping trust")
	if known(plan.STPEnabled) && plan.STPEnabled.ValueBool() != s.stpEnabled {
		cmds = append(cmds, map[bool]string{true: "spanning-tree port enable", false: "spanning-tree port disable"}[plan.STPEnabled.ValueBool()])
	}
	if known(plan.STPPortPriority) && plan.STPPortPriority.ValueInt64() != s.stpPriority {
		cmds = append(cmds, fmt.Sprintf("spanning-tree port-priority %d", plan.STPPortPriority.ValueInt64()))
	}
	if known(plan.STPLinkType) && plan.STPLinkType.ValueString() != s.stpLinkType {
		cmds = append(cmds, "spanning-tree link-type "+plan.STPLinkType.ValueString())
	}
	onOff(plan.LLDPNotification, s.lldpNotify, "lldp notification")
	// wordDiff brings a set of printed words to the planned one: on is
	// sent for a word to add, off for one to drop.
	wordDiff := func(want types.Set, have []string, on, off string) {
		if !known(want) {
			return
		}
		var vals []string
		diags.Append(want.ElementsAs(ctx, &vals, false)...)
		wanted, had := map[string]bool{}, map[string]bool{}
		for _, v := range vals {
			wanted[v] = true
		}
		sort.Strings(vals)
		for _, v := range have {
			had[v] = true
			// The power TLV cannot be switched on by itself on a
			// switch without PoE ("Failed to configure the MED
			// TLVs."); it comes back with `med med-cap`.
			if !wanted[v] && !(off == "lldp tlv " && v == "med ext-power") {
				cmds = append(cmds, off+v)
			}
		}
		for _, v := range vals {
			if !had[v] {
				cmds = append(cmds, on+v)
			}
		}
	}
	wordDiff(plan.LLDPTLVsDisabled, s.lldpTLVsOff, "no lldp tlv ", "lldp tlv ")
	wordDiff(plan.CapabilitiesOn, s.capsOn, "capabilities ", "no capabilities ")
	wordDiff(plan.CapabilitiesOff, s.capsOff, "no capabilities ", "capabilities ")
	if known(plan.LLDP) && plan.LLDP.ValueString() != s.lldp {
		if v := plan.LLDP.ValueString(); v == "disabled" {
			cmds = append(cmds, "lldp disable")
		} else {
			cmds = append(cmds, "lldp enable "+v)
		}
	}
	if known(plan.PortSecurityAction) && plan.PortSecurityAction.ValueString() != s.psAction {
		if v := plan.PortSecurityAction.ValueString(); v == "" {
			cmds = append(cmds, "no port security action")
		} else {
			cmds = append(cmds, "port security action "+v)
		}
	}
	onOff(plan.PortSecurity, s.portSecurity, "port security")
	if known(plan.MTU) && plan.MTU.ValueInt64() != s.mtu {
		if n := plan.MTU.ValueInt64(); n == 0 {
			cmds = append(cmds, "no switchport mtu")
		} else {
			cmds = append(cmds, fmt.Sprintf("switchport mtu %d", n))
		}
	}

	// The switch only accepts a mode's own VLAN commands ("Port mode
	// mismatch" otherwise), so the mode is switched first.
	mode := s.finalMode(plan)
	if mode != s.mode {
		cmds = append(cmds, "switchport mode "+mode)
	}
	wrongMode := func(attr, needs string) {
		diags.AddAttributeError(path.Root(attr), "Setting does not apply to this port mode",
			fmt.Sprintf("%s can only be set while the port mode is %s, but it is %q. Change mode or remove %[1]s.", attr, needs, mode))
	}
	nonEmpty := func(set types.Set) bool { return known(set) && len(set.Elements()) > 0 }

	// The untagged VLAN usually survives a mode change but was also seen
	// to reset, so it is sent whenever the mode changes.
	modeChanges := mode != s.mode
	switch {
	case !known(plan.AccessVLAN):
	case mode == "access":
		if plan.AccessVLAN.ValueInt64() != s.pvid || modeChanges {
			cmds = append(cmds, fmt.Sprintf("switchport access vlan %d", plan.AccessVLAN.ValueInt64()))
		}
	case plan.AccessVLAN.ValueInt64() != defaultVLAN:
		wrongMode("access_vlan", `"access"`)
	}
	switch {
	case !known(plan.NativeVLAN):
	case mode == "trunk":
		if plan.NativeVLAN.ValueInt64() != s.pvid || modeChanges {
			cmds = append(cmds, fmt.Sprintf("switchport trunk native vlan %d", plan.NativeVLAN.ValueInt64()))
		}
	case mode == "hybrid":
		if plan.NativeVLAN.ValueInt64() != s.pvid || modeChanges {
			cmds = append(cmds, fmt.Sprintf("switchport hybrid pvid %d", plan.NativeVLAN.ValueInt64()))
		}
	case plan.NativeVLAN.ValueInt64() != defaultVLAN:
		wrongMode("native_vlan", `"trunk" or "hybrid"`)
	}
	if mode != "trunk" && nonEmpty(plan.TrunkAllowedVLANs) {
		wrongMode("trunk_allowed_vlans", `"trunk"`)
	}
	if mode != "trunk" && known(plan.TrunkAllowedAll) && plan.TrunkAllowedAll.ValueBool() {
		wrongMode("trunk_allowed_all", `"trunk"`)
	}
	if mode != "hybrid" && nonEmpty(plan.HybridUntaggedVLANs) {
		wrongMode("hybrid_untagged_vlans", `"hybrid"`)
	}
	if mode != "hybrid" && nonEmpty(plan.HybridTaggedVLANs) {
		wrongMode("hybrid_tagged_vlans", `"hybrid"`)
	}

	cmds = append(cmds, extrasCommands(ctx, s.x, plan, diags)...)
	onOff(plan.PowerSave, s.powerSave, "power-save")
	onOff(plan.Shutdown, s.shutdown, "shutdown")
	return cmds
}

// memberCommands returns the CLI lines that make the port's VLAN memberships
// match the plan. s must be the state after baseCommands ran: a mode or PVID
// change leaves memberships behind that only show up then.
func (s *portState) memberCommands(ctx context.Context, plan *interfaceModel, diags *diag.Diagnostics) []string {
	var cmds []string
	diff := func(want, have map[int]bool) (add, remove []int) {
		for id := range want {
			if !have[id] {
				add = append(add, id)
			}
		}
		for id := range have {
			if !want[id] {
				remove = append(remove, id)
			}
		}
		sort.Ints(add)
		sort.Ints(remove)
		return
	}
	asSet := func(ids []int) map[int]bool {
		m := map[int]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}

	switch s.mode {
	case "trunk":
		all, have := s.trunkAll, asSet(s.trunk)
		if known(plan.TrunkAllowedAll) && plan.TrunkAllowedAll.ValueBool() != all {
			if all = plan.TrunkAllowedAll.ValueBool(); all {
				cmds = append(cmds, "switchport trunk allowed vlan all")
			} else {
				// Resets the port to its default membership, VLAN 1.
				cmds = append(cmds, "no switchport trunk allowed vlan")
				have = map[int]bool{}
				if s.pvid != 1 {
					have[1] = true
				}
			}
		}
		if !known(plan.TrunkAllowedVLANs) {
			break
		}
		want := wantedIDs(ctx, plan.TrunkAllowedVLANs, diags)
		if all {
			if len(want) > 0 {
				diags.AddAttributeError(path.Root("trunk_allowed_vlans"), "Trunk carries all VLANs",
					"The port has `switchport trunk allowed vlan all`, under which the switch ignores additions and removals. "+
						"Set trunk_allowed_all = false to manage the list, or leave trunk_allowed_vlans empty.")
				return nil
			}
			break
		}
		if want[int(s.pvid)] {
			diags.AddAttributeError(path.Root("trunk_allowed_vlans"), "Native VLAN listed as a tagged VLAN",
				fmt.Sprintf("VLAN %d is the port's native VLAN. It is always carried untagged and the switch does not list it; remove it from trunk_allowed_vlans.", s.pvid))
			return nil
		}
		// Add before remove so the port is never without its VLANs.
		add, remove := diff(want, have)
		if len(add) > 0 {
			cmds = append(cmds, "switchport trunk allowed vlan add "+cli.FormatVLANList(add))
		}
		if len(remove) > 0 {
			cmds = append(cmds, "switchport trunk allowed vlan remove "+cli.FormatVLANList(remove))
		}

	case "hybrid":
		haveU, haveT := asSet(s.hybridUntagged), asSet(s.hybridTagged)
		wantU, wantT := haveU, haveT
		if known(plan.HybridUntaggedVLANs) {
			wantU = wantedIDs(ctx, plan.HybridUntaggedVLANs, diags)
		}
		if known(plan.HybridTaggedVLANs) {
			wantT = wantedIDs(ctx, plan.HybridTaggedVLANs, diags)
		}
		for id := range wantU {
			if !wantT[id] {
				continue
			}
			if known(plan.HybridUntaggedVLANs) && known(plan.HybridTaggedVLANs) {
				diags.AddAttributeError(path.Root("hybrid_tagged_vlans"), "VLAN is both tagged and untagged",
					fmt.Sprintf("VLAN %d is in hybrid_untagged_vlans and hybrid_tagged_vlans.", id))
				return nil
			}
			// Only one list is managed: the managed one wins.
			if known(plan.HybridUntaggedVLANs) {
				delete(wantT, id)
			} else {
				delete(wantU, id)
			}
		}
		addU, _ := diff(wantU, haveU)
		addT, _ := diff(wantT, haveT)
		var remove []int
		for id := range haveU {
			if !wantU[id] && !wantT[id] {
				remove = append(remove, id)
			}
		}
		for id := range haveT {
			if !wantU[id] && !wantT[id] {
				remove = append(remove, id)
			}
		}
		sort.Ints(remove)
		if len(addU) > 0 {
			cmds = append(cmds, "switchport hybrid allowed vlan add "+cli.FormatVLANList(addU)+" untagged")
		}
		if len(addT) > 0 {
			cmds = append(cmds, "switchport hybrid allowed vlan add "+cli.FormatVLANList(addT)+" tagged")
		}
		if len(remove) > 0 {
			cmds = append(cmds, "switchport hybrid allowed vlan remove "+cli.FormatVLANList(remove))
		}
	}
	return cmds
}

// checkVLANsExist refuses to reference a VLAN that is not in the VLAN
// database. The switch does not reject that: it silently creates the VLAN,
// which would then exist outside of any fs3900_vlan resource.
func (r *interfaceResource) checkVLANsExist(ctx context.Context, plan *interfaceModel, diags *diag.Diagnostics) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	check := func(attr string, id int) {
		if _, ok := rc.VLANs[id]; !ok {
			diags.AddAttributeError(path.Root(attr), "VLAN does not exist",
				fmt.Sprintf("VLAN %d is not in the switch's VLAN database. The switch would create it implicitly; "+
					"declare it with fs3900_vlan and reference that resource instead.", id))
		}
	}
	if known(plan.AccessVLAN) {
		check("access_vlan", int(plan.AccessVLAN.ValueInt64()))
	}
	if known(plan.NativeVLAN) {
		check("native_vlan", int(plan.NativeVLAN.ValueInt64()))
	}
	for attr, set := range map[string]types.Set{
		"trunk_allowed_vlans":   plan.TrunkAllowedVLANs,
		"hybrid_untagged_vlans": plan.HybridUntaggedVLANs,
		"hybrid_tagged_vlans":   plan.HybridTaggedVLANs,
	} {
		if known(set) {
			for _, id := range sortedKeys(wantedIDs(ctx, set, diags)) {
				check(attr, id)
			}
		}
	}
}

// apply drives the port to the plan and returns the state read back.
func (r *interfaceResource) apply(ctx context.Context, plan *interfaceModel, diags *diag.Diagnostics) *interfaceModel {
	name := plan.Name.ValueString()
	cur, err := r.current(ctx, name)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return nil
	}
	if cur == nil {
		diags.AddAttributeError(path.Root("name"), "No such interface",
			fmt.Sprintf("The running-config has no `interface ethernet %s`.", name))
		return nil
	}
	base := cur.baseCommands(ctx, plan, diags)
	r.checkVLANsExist(ctx, plan, diags)
	if diags.HasError() {
		return nil
	}

	// Two steps, re-reading in between: what a mode or PVID change leaves
	// behind (the old untagged VLAN stays on as a member) is only visible
	// afterwards, and the membership lists are managed exactly.
	contexts := []string{"interface " + ifaceKey(name)}
	run := func(cmds []string) bool {
		if err := r.client.Configure(ctx, contexts, cmds); err != nil {
			diags.AddError("Cannot configure interface", err.Error())
			return false
		}
		return true
	}
	if run(base) {
		mid, err := r.current(ctx, name)
		if err != nil || mid == nil {
			diags.AddError("Cannot read back interface", fmt.Sprint(err))
			return nil
		}
		if members := mid.memberCommands(ctx, plan, diags); !diags.HasError() {
			run(members)
		}
	}

	// Even after a failure: some commands may have taken effect, so record
	// what the switch has now.
	after, err := r.current(ctx, name)
	if err != nil || after == nil {
		diags.AddError("Cannot read back interface", fmt.Sprint(err))
		return nil
	}
	m := after.toModel(ctx, name, diags)
	return &m
}

func (r *interfaceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan interfaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m := r.apply(ctx, &plan, &resp.Diagnostics)
	if m == nil || resp.Diagnostics.HasError() {
		// Nothing is "created" on the switch, so a failed adoption leaves
		// no resource behind.
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *interfaceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state interfaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.Name.ValueString()
	cur, err := r.current(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if cur == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	m := cur.toModel(ctx, name, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *interfaceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan interfaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m := r.apply(ctx, &plan, &resp.Diagnostics); m != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
	}
}

func (r *interfaceResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
	// A physical port cannot be deleted; forgetting it is all there is to do.
}

func (r *interfaceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !ifaceNameRE.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import id", "Expected a port name such as 1/5, or a port-channel such as \"port-channel 6\".")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), ifaceKey(req.ID))...)
}
