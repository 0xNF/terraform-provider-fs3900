package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// Per-port QoS, voice VLAN, ARP inspection and IP source guard settings of
// fs3900_interface. They are read straight from the lines of the interface
// block. Defaults, none of them printed: trust mode cos, default priority 0,
// queue mode wrr with weights 1 2 4 6 8 10 12 14, no voice VLAN mode, OUI
// rule on, voice CoS 6, ARP untrusted at 15 packets per second, no source
// guard.

const (
	strictQueueMode    = "strict"
	weightsHiddenUnder = "the switch hides and refuses to reset queue weights while the queue mode is strict"
)

var queueModeRE = regexp.MustCompile(`^(wrr|strict|strict-wrr( [01]){8})$`)

func extrasSchema() map[string]schema.Attribute {
	keepS := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	keepI := []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}
	keepB := []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}
	qosMap := func(table, what, key, keyRE, keyMsg, value, valueRE string) schema.MapAttribute {
		return schema.MapAttribute{
			ElementType: types.StringType,
			Optional:    true, Computed: true,
			Description: what + " (`qos map " + table + "`): " + key + " => " + value + ", numbers separated by one space. " +
				"Holds exactly the entries that differ from the switch's defaults; others go back to their default. " +
				"An entry given its default value fails the apply, because the switch does not print it.",
			Validators: []validator.Map{
				mapvalidator.KeysAre(stringvalidator.RegexMatches(regexp.MustCompile(keyRE), "must be "+keyMsg)),
				mapvalidator.ValueStringsAre(stringvalidator.RegexMatches(regexp.MustCompile(valueRE), "must be "+value)),
			},
			PlanModifiers: []planmodifier.Map{mapplanmodifier.UseStateForUnknown()},
		}
	}
	const phbDrop, phbDropRE = "`<priority 0-7> <drop precedence 0, 1 or 3>`", `^[0-7] [013]$`
	return map[string]schema.Attribute{
		"qos_cos_dscp": qosMap("cos-dscp", "Priority of incoming frames by CoS and CFI, used with trust mode `cos`; default: priority = CoS, drop precedence 0",
			"`<cos 0-7> <cfi 0-1>`", `^[0-7] [01]$`, "`<cos 0-7> <cfi 0-1>`", phbDrop, phbDropRE),
		"qos_dscp_mutation": qosMap("dscp-mutation", "Priority of incoming packets by DSCP, used with trust mode `dscp`",
			"`<dscp 0-63>`", `^([0-9]|[1-5][0-9]|6[0-3])$`, "a DSCP value, 0-63", phbDrop, phbDropRE),
		"qos_dscp_cos": qosMap("dscp-cos", "CoS and CFI written to outgoing frames by priority and drop precedence; default: CoS = priority, CFI 0",
			phbDrop, phbDropRE, phbDrop, "`<cos 0-7> <cfi 0-1>`", `^[0-7] [01]$`),
		"qos_default_drop_precedence": qosMap("default-drop-precedence", "Drop precedence by priority; default 0",
			"`<priority 0-7>`", `^[0-7]$`, "a priority, 0-7", "`<drop precedence 0, 1 or 3>`", `^[013]$`),
		"qos_ip_port_dscp": qosMap("ip-port-dscp", "Priority by TCP or UDP destination port; none by default",
			"`tcp|udp <port>`", `^(tcp|udp) ([0-9]|[1-9][0-9]{1,4})$`, "`tcp <port>` or `udp <port>`", phbDrop, phbDropRE),
		"qos_ip_prec_dscp": schema.ListAttribute{
			ElementType: types.StringType,
			Optional:    true, Computed: true,
			Description: "Priority by IP precedence 0 to 7, used with trust mode `ip-precedence` (`qos map ip-prec-dscp`): eight " + phbDrop +
				" strings. Default `0 0`, `1 0`, ... `7 0`.",
			Validators: []validator.List{
				listvalidator.SizeBetween(8, 8),
				listvalidator.ValueStringsAre(stringvalidator.RegexMatches(regexp.MustCompile(phbDropRE), "must be "+phbDrop)),
			},
			PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
		},
		"qos_trust_mode": schema.StringAttribute{
			Optional: true, Computed: true,
			Description:   "Which marking of incoming frames sets their priority (`qos map trust-mode`): `cos` (default), `dscp` or `ip-precedence`.",
			Validators:    []validator.String{stringvalidator.OneOf("cos", "dscp", "ip-precedence")},
			PlanModifiers: keepS,
		},
		"default_priority": schema.Int64Attribute{
			Optional: true, Computed: true,
			Description:   "Priority given to untagged frames (`switchport priority default`), 0-7. Default 0.",
			Validators:    []validator.Int64{int64validator.Between(0, 7)},
			PlanModifiers: keepI,
		},
		"queue_mode": schema.StringAttribute{
			Optional: true, Computed: true,
			Description: "Egress scheduling (`queue mode`): `wrr` (default), `strict`, or `strict-wrr` followed by eight 0/1 flags, " +
				"one per queue from 0 up, 1 marking a strict queue, e.g. `strict-wrr 0 0 0 0 0 0 1 1`.",
			Validators:    []validator.String{stringvalidator.RegexMatches(queueModeRE, "must be wrr, strict, or strict-wrr with eight 0/1 flags")},
			PlanModifiers: keepS,
		},
		"queue_weights": schema.ListAttribute{
			ElementType: types.Int64Type,
			Optional:    true, Computed: true,
			Description: "Weights of queues 0 to 7 (`queue weight`), each 1-15. Default 1, 2, 4, 6, 8, 10, 12, 14. " +
				"Not usable with `queue_mode = \"strict\"`: " + weightsHiddenUnder + ".",
			Validators: []validator.List{
				listvalidator.SizeBetween(8, 8),
				listvalidator.ValueInt64sAre(int64validator.Between(1, 15)),
			},
			PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
		},
		"voice_vlan_mode": schema.StringAttribute{
			Optional: true, Computed: true,
			Description: "How the port joins the voice VLAN of fs3900_voice_vlan (`voice vlan auto|manual`); \"\" (default) for not at all. " +
				"The switch only shows the two rule settings while a mode is set.",
			Validators:    []validator.String{stringvalidator.OneOf("", "auto", "manual")},
			PlanModifiers: keepS,
		},
		"voice_vlan_rule_oui": schema.BoolAttribute{
			Optional: true, Computed: true,
			Description:   "Recognise phones by the OUIs listed in fs3900_voice_vlan (`voice vlan rule oui`). On by default; one of the two rules must stay on.",
			PlanModifiers: keepB,
		},
		"voice_vlan_rule_lldp": schema.BoolAttribute{
			Optional: true, Computed: true,
			Description:   "Recognise phones by LLDP (`voice vlan rule lldp`).",
			PlanModifiers: keepB,
		},
		"voice_vlan_security": schema.BoolAttribute{
			Optional: true, Computed: true,
			Description:   "Drop voice VLAN frames that do not come from a recognised phone (`voice vlan security`).",
			PlanModifiers: keepB,
		},
		"voice_vlan_cos": schema.Int64Attribute{
			Optional: true, Computed: true,
			Description:   "CoS given to voice traffic (`voice vlan set cos`), 0-6. Default 6.",
			Validators:    []validator.Int64{int64validator.Between(0, 6)},
			PlanModifiers: keepI,
		},
		"arp_inspection_trust": schema.BoolAttribute{
			Optional: true, Computed: true,
			Description:   "Exempt the port from ARP inspection (`ip arp inspection trust`).",
			PlanModifiers: keepB,
		},
		"arp_inspection_rate_limit": schema.Int64Attribute{
			Optional: true, Computed: true,
			Description:   "ARP packets per second accepted on the port (`ip arp inspection limit rate`), 0-2048; -1 for no limit. Default 15.",
			Validators:    []validator.Int64{int64validator.Between(-1, 2048)},
			PlanModifiers: keepI,
		},
		"ip_source_guard": schema.StringAttribute{
			Optional: true, Computed: true,
			Description: "IP source guard (`ip source sip|sip-mac`): `sip` filters on source address, `sip-mac` on address and MAC, " +
				"against DHCP snooping and fs3900_ip_source_binding entries; \"\" (default) for off. " +
				"With no matching entry the port passes no IP traffic.",
			Validators:    []validator.String{stringvalidator.OneOf("", "sip", "sip-mac")},
			PlanModifiers: keepS,
		},
		"ip_source_guard_table": schema.StringAttribute{
			Optional: true, Computed: true,
			Description:   "Binding table IP source guard filters by (`ip source mode`): `mac` (default) or `acl`.",
			Validators:    []validator.String{stringvalidator.OneOf("mac", "acl")},
			PlanModifiers: keepS,
		},
		"ip_source_guard_max_acl_bindings": schema.Int64Attribute{
			Optional: true, Computed: true,
			Description:   "Most entries the port may have in the ACL table (`ip source mode acl max-binding`), 1-32. Default 16.",
			Validators:    []validator.Int64{int64validator.Between(1, 32)},
			PlanModifiers: keepI,
		},
		"ip_source_guard_max_mac_bindings": schema.Int64Attribute{
			Optional: true, Computed: true,
			Description:   "Most entries the port may have in the MAC table (`ip source mode mac max-binding`), 1-32. Default 16.",
			Validators:    []validator.Int64{int64validator.Between(1, 32)},
			PlanModifiers: keepI,
		},
		"ipv6_source_guard": schema.BoolAttribute{
			Optional: true, Computed: true,
			Description: "IPv6 source guard (`ipv6 source sip`): only source addresses with a fs3900_ipv6_source_binding or a learned binding pass. " +
				"Off by default.",
			PlanModifiers: keepB,
		},
		"ipv6_source_guard_max_bindings": schema.Int64Attribute{
			Optional: true, Computed: true,
			Description:   "Most IPv6 source guard entries on the port (`ipv6 source max-binding`), 1-5. Default 5.",
			Validators:    []validator.Int64{int64validator.Between(1, 5)},
			PlanModifiers: keepI,
		},
	}
}

func fillExtras(ctx context.Context, x cli.PortExtras, m *interfaceModel, diags *diag.Diagnostics) {
	m.QoSTrustMode = types.StringValue(x.QosTrust)
	m.DefaultPriority = types.Int64Value(x.DefaultPrio)
	m.QueueMode = types.StringValue(x.QueueMode)
	w, d := types.ListValueFrom(ctx, types.Int64Type, x.QueueWeights)
	diags.Append(d...)
	m.QueueWeights = w
	m.VoiceVLANMode = types.StringValue(x.VoiceMode)
	m.VoiceVLANRuleOUI = types.BoolValue(x.VoiceOUI)
	m.VoiceVLANRuleLLDP = types.BoolValue(x.VoiceLLDP)
	m.VoiceVLANSecurity = types.BoolValue(x.VoiceSecurity)
	m.VoiceVLANCoS = types.Int64Value(x.VoiceCoS)
	m.ARPInspectionTrust = types.BoolValue(x.ArpTrust)
	m.ARPInspectionRate = types.Int64Value(x.ArpRate)
	m.IPSourceGuard = types.StringValue(x.SourceGuard)
	m.IPSourceTable = types.StringValue(x.SourceTable)
	m.IPSourceMaxACL = types.Int64Value(x.SourceMaxACL)
	m.IPSourceMaxMAC = types.Int64Value(x.SourceMaxMAC)
	m.IPv6SourceGuard = types.BoolValue(x.IPv6SourceGuard)
	m.IPv6SourceMax = types.Int64Value(x.IPv6SourceMax)
	for table, dst := range qosMapAttrs(m) {
		v, d := types.MapValueFrom(ctx, types.StringType, x.QoSMaps[table])
		diags.Append(d...)
		*dst = v
	}
	prec, d := types.ListValueFrom(ctx, types.StringType, x.QoSIPPrec)
	diags.Append(d...)
	m.QoSIPPrecDSCP = prec
}

// qosMapAttrs pairs each mapping table with its attribute.
func qosMapAttrs(m *interfaceModel) map[string]*types.Map {
	return map[string]*types.Map{
		"cos-dscp": &m.QoSCoSDSCP, "dscp-mutation": &m.QoSDSCPMutation, "dscp-cos": &m.QoSDSCPCoS,
		"default-drop-precedence": &m.QoSDropPrecedence, "ip-port-dscp": &m.QoSIPPortDSCP,
	}
}

// commands returns the lines that move the port from x to the known values
// of the plan.
func extrasCommands(ctx context.Context, x cli.PortExtras, plan *interfaceModel, diags *diag.Diagnostics) []string {
	var cmds []string
	add := func(format string, a ...any) { cmds = append(cmds, fmt.Sprintf(format, a...)) }
	flag := func(want types.Bool, have bool, line string) {
		if known(want) && want.ValueBool() != have {
			if want.ValueBool() {
				add("%s", line)
			} else {
				add("no %s", line)
			}
		}
	}
	if known(plan.QoSTrustMode) && plan.QoSTrustMode.ValueString() != x.QosTrust {
		add("qos map trust-mode %s", plan.QoSTrustMode.ValueString())
	}
	if known(plan.DefaultPriority) && plan.DefaultPriority.ValueInt64() != x.DefaultPrio {
		add("switchport priority default %d", plan.DefaultPriority.ValueInt64())
	}
	mode := x.QueueMode
	if known(plan.QueueMode) {
		mode = plan.QueueMode.ValueString()
		if mode != x.QueueMode {
			add("queue mode %s", mode)
		}
	}
	if known(plan.QueueWeights) {
		var want []int64
		diags.Append(plan.QueueWeights.ElementsAs(ctx, &want, false)...)
		if fmt.Sprint(want) != fmt.Sprint(x.QueueWeights) {
			if mode == strictQueueMode {
				diags.AddError("Queue weights cannot be set in strict mode", "queue_weights differs from what the port has, but "+weightsHiddenUnder+".")
			} else {
				add("queue weight %s", strings.Trim(fmt.Sprint(want), "[]"))
			}
		}
	}
	if known(plan.VoiceVLANMode) && plan.VoiceVLANMode.ValueString() != x.VoiceMode {
		if v := plan.VoiceVLANMode.ValueString(); v == "" {
			add("no voice vlan")
		} else {
			add("voice vlan %s", v)
		}
	}
	// A rule is switched on before the other is switched off: the switch
	// refuses to leave a port without one ("Fail to set voice vlan rule.").
	wantOUI, wantLLDP := x.VoiceOUI, x.VoiceLLDP
	if known(plan.VoiceVLANRuleOUI) {
		wantOUI = plan.VoiceVLANRuleOUI.ValueBool()
	}
	if known(plan.VoiceVLANRuleLLDP) {
		wantLLDP = plan.VoiceVLANRuleLLDP.ValueBool()
	}
	if !wantOUI && !wantLLDP {
		diags.AddError("No voice VLAN rule left", "voice_vlan_rule_oui and voice_vlan_rule_lldp cannot both be off; the switch refuses it.")
	}
	for _, on := range []bool{true, false} {
		if wantOUI == on && wantOUI != x.VoiceOUI {
			flag(types.BoolValue(wantOUI), x.VoiceOUI, "voice vlan rule oui")
		}
		if wantLLDP == on && wantLLDP != x.VoiceLLDP {
			flag(types.BoolValue(wantLLDP), x.VoiceLLDP, "voice vlan rule lldp")
		}
	}
	flag(plan.VoiceVLANSecurity, x.VoiceSecurity, "voice vlan security")
	if known(plan.VoiceVLANCoS) && plan.VoiceVLANCoS.ValueInt64() != x.VoiceCoS {
		add("voice vlan set cos %d", plan.VoiceVLANCoS.ValueInt64())
	}
	flag(plan.ARPInspectionTrust, x.ArpTrust, "ip arp inspection trust")
	if known(plan.ARPInspectionRate) && plan.ARPInspectionRate.ValueInt64() != x.ArpRate {
		switch n := plan.ARPInspectionRate.ValueInt64(); n {
		case cli.ARPRateUnlimited:
			add("ip arp inspection limit none")
		case cli.DefaultARPRate:
			add("no ip arp inspection limit")
		default:
			add("ip arp inspection limit rate %d", n)
		}
	}
	if known(plan.IPSourceGuard) && plan.IPSourceGuard.ValueString() != x.SourceGuard {
		if v := plan.IPSourceGuard.ValueString(); v == "" {
			add("no ip source")
		} else {
			add("ip source %s", v)
		}
	}
	// Mapping tables: one command per entry. Entries no longer listed go
	// back to their defaults first.
	for _, table := range cli.QoSMapTables {
		want := qosMapAttrs(plan)[table]
		if !known(*want) {
			continue
		}
		wantM, haveM := map[string]string{}, x.QoSMaps[table]
		diags.Append(want.ElementsAs(ctx, &wantM, false)...)
		for _, k := range sortedStrKeys(haveM) {
			if _, keep := wantM[k]; !keep {
				add("no qos map %s %s", table, k)
			}
		}
		for _, k := range sortedStrKeys(wantM) {
			switch v := wantM[k]; {
			case v == haveM[k]:
			case table == "ip-port-dscp":
				add("qos map %s %s to %s", table, k, v)
			default:
				add("qos map %s %s from %s", table, v, k)
			}
		}
	}
	if known(plan.QoSIPPrecDSCP) {
		var want []string
		diags.Append(plan.QoSIPPrecDSCP.ElementsAs(ctx, &want, false)...)
		if strings.Join(want, " ") != strings.Join(x.QoSIPPrec, " ") {
			if strings.Join(want, " ") == strings.Join(cli.DefaultQoSIPPrec, " ") {
				add("no qos map ip-prec-dscp")
			} else {
				add("qos map ip-prec-dscp %s", strings.Join(want, " "))
			}
		}
	}
	if known(plan.IPSourceTable) && plan.IPSourceTable.ValueString() != x.SourceTable {
		add("ip source mode %s", plan.IPSourceTable.ValueString())
	}
	if known(plan.IPSourceMaxACL) && plan.IPSourceMaxACL.ValueInt64() != x.SourceMaxACL {
		add("ip source mode acl max-binding %d", plan.IPSourceMaxACL.ValueInt64())
	}
	if known(plan.IPSourceMaxMAC) && plan.IPSourceMaxMAC.ValueInt64() != x.SourceMaxMAC {
		add("ip source mode mac max-binding %d", plan.IPSourceMaxMAC.ValueInt64())
	}
	if known(plan.IPv6SourceGuard) && plan.IPv6SourceGuard.ValueBool() != x.IPv6SourceGuard {
		if plan.IPv6SourceGuard.ValueBool() {
			add("ipv6 source sip")
		} else {
			add("no ipv6 source")
		}
	}
	if known(plan.IPv6SourceMax) && plan.IPv6SourceMax.ValueInt64() != x.IPv6SourceMax {
		add("ipv6 source max-binding %d", plan.IPv6SourceMax.ValueInt64())
	}
	return cmds
}

func sortedStrKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
