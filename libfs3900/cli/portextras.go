package cli

import (
	"strconv"
	"strings"
)

// Defaults of the per-port settings below; the switch prints none of them.
var DefaultQueueWeights = []int64{1, 2, 4, 6, 8, 10, 12, 14}

const (
	DefaultVoiceCoS  = 6
	DefaultARPRate   = 15
	ARPRateUnlimited = -1 // `ip arp inspection limit none`
	DefaultQueueMode = "wrr"
	DefaultQoSTrust  = "cos"

	DefaultSourceTable   = "mac"
	DefaultSourceMax     = 16
	DefaultIPv6SourceMax = 5
)

// PortExtras holds the per-port QoS, voice VLAN, ARP inspection and source
// guard settings of an interface block, defaults filled in.
type PortExtras struct {
	QosTrust      string
	DefaultPrio   int64
	QueueMode     string
	QueueWeights  []int64
	VoiceMode     string
	VoiceOUI      bool
	VoiceLLDP     bool
	VoiceSecurity bool
	VoiceCoS      int64
	ArpTrust      bool
	ArpRate       int64
	SourceGuard   string
	// SourceTable is the binding table the guard filters by: "mac" (the
	// default) or "acl". SourceMaxACL and SourceMaxMAC limit each table.
	SourceTable     string
	SourceMaxACL    int64
	SourceMaxMAC    int64
	IPv6SourceGuard bool
	IPv6SourceMax   int64

	// QoS mapping tables, holding only the entries the switch prints:
	// those that differ from its defaults. Keys and values are the
	// numbers as printed, space separated. See ParseQoSMapLine.
	QoSMaps map[string]map[string]string
	// QoSIPPrec is the ip-prec-dscp table, eight "phb drop" pairs.
	QoSIPPrec []string
}

// The per-port QoS mapping tables that are key/value maps.
var QoSMapTables = []string{"cos-dscp", "dscp-mutation", "dscp-cos", "default-drop-precedence", "ip-port-dscp"}

// DefaultQoSIPPrec is the ip-prec-dscp table when no line is printed.
var DefaultQoSIPPrec = []string{"0 0", "1 0", "2 0", "3 0", "4 0", "5 0", "6 0", "7 0"}

// ParseQoSMapLine decodes one `qos map <table> ...` line into entries.
//
//	cos-dscp P D from (cos cfi)...        key "cos cfi" -> "P D"
//	dscp-mutation P D from dscp...        key "dscp"    -> "P D"
//	dscp-cos C F from (phb drop)...       key "phb drop" -> "C F"
//	default-drop-precedence D from phb... key "phb"     -> "D"
//	ip-port-dscp tcp|udp PORT to P D      key "tcp PORT" -> "P D"
//	phb-queue Q from phb...               key "phb"     -> "Q"
func ParseQoSMapLine(line string) (table string, entries map[string]string) {
	f := strings.Fields(line)
	if len(f) < 5 || f[0] != "qos" || f[1] != "map" {
		return "", nil
	}
	table, f, entries = f[2], f[3:], map[string]string{}
	group := func(valueLen, keyLen int) {
		if len(f) <= valueLen+1 || f[valueLen] != "from" || (len(f)-valueLen-1)%keyLen != 0 {
			return
		}
		value := strings.Join(f[:valueLen], " ")
		for i := valueLen + 1; i < len(f); i += keyLen {
			entries[strings.Join(f[i:i+keyLen], " ")] = value
		}
	}
	switch table {
	case "cos-dscp":
		group(2, 2)
	case "dscp-mutation":
		group(2, 1)
	case "dscp-cos":
		group(2, 2)
	case "default-drop-precedence", "phb-queue":
		group(1, 1)
	case "ip-port-dscp":
		if len(f) == 5 && f[2] == "to" {
			entries[f[0]+" "+f[1]] = f[3] + " " + f[4]
		}
	default:
		return "", nil
	}
	return table, entries
}

// ParsePortExtras reads them from the lines of an interface block.
func ParsePortExtras(lines []string) PortExtras {
	x := PortExtras{
		QosTrust: DefaultQoSTrust, QueueMode: DefaultQueueMode, QueueWeights: DefaultQueueWeights,
		VoiceOUI: true, VoiceCoS: DefaultVoiceCoS, ArpRate: DefaultARPRate,
		SourceTable: DefaultSourceTable, SourceMaxACL: DefaultSourceMax, SourceMaxMAC: DefaultSourceMax, IPv6SourceMax: DefaultIPv6SourceMax,
	}
	x.QoSMaps, x.QoSIPPrec = map[string]map[string]string{}, DefaultQoSIPPrec
	for _, t := range QoSMapTables {
		x.QoSMaps[t] = map[string]string{}
	}
	num := func(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		f := strings.Fields(l)
		switch {
		case len(f) == 4 && strings.HasPrefix(l, "qos map trust-mode "):
			x.QosTrust = f[3]
		case len(f) == 19 && strings.HasPrefix(l, "qos map ip-prec-dscp "):
			pairs := make([]string, 8)
			for i := range pairs {
				pairs[i] = f[3+2*i] + " " + f[4+2*i]
			}
			x.QoSIPPrec = pairs
		case strings.HasPrefix(l, "qos map "):
			if table, entries := ParseQoSMapLine(l); x.QoSMaps[table] != nil {
				for k, v := range entries {
					x.QoSMaps[table][k] = v
				}
			}
		case len(f) == 4 && strings.HasPrefix(l, "switchport priority default "):
			x.DefaultPrio = num(f[3])
		case strings.HasPrefix(l, "queue mode "):
			x.QueueMode = strings.TrimPrefix(l, "queue mode ")
		case len(f) == 10 && strings.HasPrefix(l, "queue weight "):
			w := make([]int64, 8)
			for i := range w {
				w[i] = num(f[2+i])
			}
			x.QueueWeights = w
		case l == "voice vlan auto", l == "voice vlan manual":
			x.VoiceMode = f[2]
		case l == "no voice vlan rule oui":
			x.VoiceOUI = false
		case l == "voice vlan rule lldp":
			x.VoiceLLDP = true
		case l == "voice vlan security":
			x.VoiceSecurity = true
		case len(f) == 5 && strings.HasPrefix(l, "voice vlan set cos "):
			x.VoiceCoS = num(f[4])
		case l == "ip arp inspection trust":
			x.ArpTrust = true
		case l == "ip arp inspection limit none":
			x.ArpRate = ARPRateUnlimited
		case len(f) == 6 && strings.HasPrefix(l, "ip arp inspection limit rate "):
			x.ArpRate = num(f[5])
		case l == "ip source sip", l == "ip source sip-mac":
			x.SourceGuard = f[2]
		case l == "ip source mode acl":
			x.SourceTable = "acl"
		case len(f) == 6 && strings.HasPrefix(l, "ip source mode acl max-binding "):
			x.SourceMaxACL = num(f[5])
		case len(f) == 6 && strings.HasPrefix(l, "ip source mode mac max-binding "):
			x.SourceMaxMAC = num(f[5])
		case l == "ipv6 source sip":
			x.IPv6SourceGuard = true
		case len(f) == 4 && strings.HasPrefix(l, "ipv6 source max-binding "):
			x.IPv6SourceMax = num(f[3])
		}
	}
	return x
}
