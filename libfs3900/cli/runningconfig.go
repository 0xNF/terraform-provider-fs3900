package cli

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// DefaultRateLimit is the rate, in kbit/s, a port's rate limit has until one
// is set. The switch prints `rate-limit input` without a number for it.
const DefaultRateLimit = 1000000

// RunningConfig is the parsed form of `show running-config`.
type RunningConfig struct {
	Raw        string
	VLANs      map[int]VLAN
	Interfaces map[string]*Interface // key: "ethernet 1/5", "vlan 100"

	// Global holds the top-level lines, in order, without block headers
	// that only introduce a known block (`interface ...`, `vlan database`).
	Global []string
	// Sections maps a block header ("interface ethernet 1/5",
	// "vlan database", "line vty") to the lines inside it, in order.
	Sections map[string][]string
}

// NormalizeLine trims a config line and collapses runs of whitespace, so
// lines can be compared regardless of indentation and spacing.
func NormalizeLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// LinesIn returns the lines of a context: "" for global config, otherwise a
// block header as it appears in the running-config.
func (rc *RunningConfig) LinesIn(context string) []string {
	if context == "" {
		return rc.Global
	}
	return rc.Sections[NormalizeLine(context)]
}

// parseSections fills Global and Sections. A block is a top-level line
// followed by indented lines; it ends at "!" or the next top-level line.
// `interface ...` and `vlan database` blocks only end at "!", because saved
// config files contain unindented lines inside them.
func (rc *RunningConfig) parseSections(text string) {
	rc.Sections = map[string][]string{}
	cur, strict := "", false
	for _, raw := range strings.Split(text, "\n") {
		raw = strings.TrimRight(raw, "\r")
		line := NormalizeLine(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "!") {
			cur, strict = "", false
			continue
		}
		indented := raw[0] == ' ' || raw[0] == '\t'
		switch {
		case strings.HasPrefix(line, "interface ") || line == "vlan database":
			cur, strict = line, true
			if _, ok := rc.Sections[cur]; !ok {
				rc.Sections[cur] = nil
			}
		case !strict && (strings.HasPrefix(line, "ipv6 mld snooping") || strings.HasPrefix(line, "qos map phb-queue ")):
			// The switch prints most MLD snooping lines, and the global
			// queue map, indented though they are global; they must not
			// become a block of the line above.
			rc.Global = append(rc.Global, line)
			cur = ""
		case cur != "" && (indented || strict):
			rc.Sections[cur] = append(rc.Sections[cur], line)
		default:
			rc.Global = append(rc.Global, line)
			cur, strict = line, false
		}
	}
}

// VLAN is one entry of the `vlan database` block.
type VLAN struct {
	ID   int
	Name string
}

// Interface holds the lines of one `interface ...` block plus the decoded
// switchport settings. Fields are nil / zero when the line is absent, which
// on the switch means "default".
type Interface struct {
	Name  string
	Lines []string

	Description       *string
	Mode              *string
	AccessVLAN        *int
	NativeVLAN        *int
	TrunkAllowedVLANs []int
	// TrunkRemovedVLANs are ids the switch lists with `... vlan remove`,
	// which it prints for default members that were taken out (VLAN 1).
	TrunkRemovedVLANs []int
	TrunkAllowedAll   bool

	// Hybrid mode. HybridRemovedVLANs has the same role as
	// TrunkRemovedVLANs. Untagged membership of VLAN 1 is the default and is
	// not printed; see the provider for how that is filled in.
	HybridPVID          *int
	HybridUntaggedVLANs []int
	HybridTaggedVLANs   []int
	HybridRemovedVLANs  []int
	MTU                 *int
	Shutdown            bool
	NoNegotiation       bool
	PowerSave           bool
	FlowControl         bool

	// IPAddress and Netmask of a VLAN interface, "" if it has none.
	IPAddress, Netmask string

	PortSecurity       bool
	PortSecurityMaxMAC int    // 0 = default
	PortSecurityAction string // "" = default
	LoopbackDetect     bool

	// STPEdgePort is "on", "off", or "" for the default, automatic
	// detection.
	STPEdgePort  string
	STPBPDUGuard bool
	STPRootGuard bool

	// ChannelGroup is the port-channel this port is a member of, 0 for
	// none; ChannelMode is "on" (static) or "auto" (LACP).
	ChannelGroup int
	ChannelMode  string

	// Rate limits in kbit/s, 0 when off. The switch remembers a rate while
	// the limit is off and prints both `rate-limit input N` and
	// `no rate-limit input`; that reads as 0 here.
	RateLimitInput, RateLimitOutput int
	rateInOff, rateOutOff           bool
	NoLinkTraps                     bool
	// Storm control in packets per second by traffic type (broadcast,
	// multicast, unknown-unicast); absent when off.
	StormControl map[string]int
	SpeedDuplex  *string // forced speed, nil = switch default (100full on copper)
	IPACLIn      string  // `ip service-acl NAME in`, "" = none
	// Per-port spanning tree and LLDP settings; zero values are the
	// switch defaults (cost automatic, priority 128, link type auto,
	// spanning tree on, LLDP txrx).
	STPPathCost     int
	STPPortPriority *int
	STPLinkType     string
	STPDisabled     bool
	LLDPMode        string // "rxonly", "txonly", "disabled" or ""
	DHCPSnoopTrust  bool
	// Advertised capabilities and LLDP TLVs are printed only where they
	// differ from the port's defaults: `capabilities X` / `no capabilities
	// X`, `no lldp tlv <class> <name>`, `no lldp notification`.
	CapabilitiesOn     []string
	CapabilitiesOff    []string
	LLDPTLVsOff        []string // "<class> <name>"
	LLDPNoNotification bool
	DHCPSnoopMaxNum    int // 0 = default
	IPACLOut           string
	MACACLIn           string // `mac service-acl NAME in`
	MACACLOut          string
}

// ParseRunningConfig parses the text of `show running-config`.
//
// Blocks are delimited by "!" lines rather than indentation, because the
// switch prints some lines of an interface block without indentation.
func ParseRunningConfig(text string) *RunningConfig {
	rc := &RunningConfig{
		Raw:        text,
		VLANs:      map[int]VLAN{},
		Interfaces: map[string]*Interface{},
	}

	const (
		blockNone = iota
		blockVLAN
		blockInterface
	)
	block := blockNone
	var cur *Interface

	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "!") {
			block, cur = blockNone, nil
			continue
		}
		fields := strings.Fields(line)

		switch {
		case line == "vlan database":
			block, cur = blockVLAN, nil
			continue
		case fields[0] == "interface" && len(fields) >= 2:
			name := strings.Join(fields[1:], " ")
			block = blockInterface
			cur = rc.Interfaces[name]
			if cur == nil {
				cur = &Interface{Name: name}
				rc.Interfaces[name] = cur
			}
			continue
		}

		switch block {
		case blockVLAN:
			for _, v := range parseVLANLine(fields) {
				rc.VLANs[v.ID] = v
			}
		case blockInterface:
			cur.Lines = append(cur.Lines, line)
			cur.apply(line, fields)
		}
	}

	rc.parseSections(text)

	for _, ifc := range rc.Interfaces {
		ifc.TrunkRemovedVLANs = uniqueSorted(ifc.TrunkRemovedVLANs)
		removed := map[int]bool{}
		for _, id := range ifc.TrunkRemovedVLANs {
			removed[id] = true
		}
		var kept []int
		for _, id := range ifc.TrunkAllowedVLANs {
			if !removed[id] {
				kept = append(kept, id)
			}
		}
		ifc.TrunkAllowedVLANs = uniqueSorted(kept)

		ifc.HybridRemovedVLANs = uniqueSorted(ifc.HybridRemovedVLANs)
		ifc.HybridUntaggedVLANs = without(ifc.HybridUntaggedVLANs, ifc.HybridRemovedVLANs)
		ifc.HybridTaggedVLANs = without(ifc.HybridTaggedVLANs, ifc.HybridRemovedVLANs)
	}
	return rc
}

// parseVLANLine handles the forms the switch prints in `vlan database`:
//
//	VLAN 100 name Infra        (live output: upper-case keyword)
//	vlan 100 name Infra        (saved config files)
//	vlan 1036-1047           (unnamed VLANs, collapsed into a range)
func parseVLANLine(f []string) []VLAN {
	if len(f) < 2 || !strings.EqualFold(f[0], "vlan") {
		return nil
	}
	ids, err := ParseVLANList(f[1])
	if err != nil {
		return nil
	}
	name := ""
	for i := 2; i+1 < len(f); i++ {
		if f[i] == "name" {
			name = f[i+1]
			break
		}
	}
	out := make([]VLAN, len(ids))
	for i, id := range ids {
		out[i] = VLAN{ID: id, Name: name}
	}
	return out
}

func (ifc *Interface) apply(line string, f []string) {
	atoi := func(s string) *int {
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil
		}
		return &n
	}
	switch {
	case f[0] == "description":
		d := strings.TrimSpace(strings.TrimPrefix(line, "description"))
		ifc.Description = &d
	case line == "shutdown":
		ifc.Shutdown = true
	case line == "no negotiation":
		ifc.NoNegotiation = true
	case line == "power-save":
		ifc.PowerSave = true
	case line == "flowcontrol":
		ifc.FlowControl = true
	case len(f) == 4 && f[0] == "ip" && f[1] == "address":
		ifc.IPAddress, ifc.Netmask = f[2], f[3]
	case line == "port security":
		ifc.PortSecurity = true
	case len(f) == 4 && f[0] == "port" && f[1] == "security" && f[2] == "max-mac-count":
		if n := atoi(f[3]); n != nil {
			ifc.PortSecurityMaxMAC = *n
		}
	case len(f) == 4 && f[0] == "port" && f[1] == "security" && f[2] == "action":
		ifc.PortSecurityAction = f[3]
	case line == "loopback-detect enable":
		ifc.LoopbackDetect = true
	case len(f) == 2 && f[0] == "spanning-tree" && f[1] == "path-cost", len(f) == 3 && f[0] == "spanning-tree" && f[1] == "path-cost":
		if len(f) == 3 {
			if n := atoi(f[2]); n != nil {
				ifc.STPPathCost = *n
			}
		}
	case len(f) == 3 && f[0] == "spanning-tree" && f[1] == "port-priority":
		ifc.STPPortPriority = atoi(f[2])
	case len(f) == 3 && f[0] == "spanning-tree" && f[1] == "link-type":
		ifc.STPLinkType = f[2]
	case line == "spanning-tree port disable":
		ifc.STPDisabled = true
	case len(f) == 2 && f[0] == "capabilities":
		ifc.CapabilitiesOn = append(ifc.CapabilitiesOn, f[1])
	case len(f) == 3 && f[0] == "no" && f[1] == "capabilities":
		ifc.CapabilitiesOff = append(ifc.CapabilitiesOff, f[2])
	case len(f) == 5 && f[0] == "no" && f[1] == "lldp" && f[2] == "tlv":
		ifc.LLDPTLVsOff = append(ifc.LLDPTLVsOff, f[3]+" "+f[4])
	case line == "no lldp notification":
		ifc.LLDPNoNotification = true
	case line == "lldp disable":
		ifc.LLDPMode = "disabled"
	case len(f) == 3 && f[0] == "lldp" && f[1] == "enable":
		ifc.LLDPMode = f[2]
	case line == "dhcp snooping trust":
		ifc.DHCPSnoopTrust = true
	case len(f) == 4 && f[0] == "dhcp" && f[1] == "snooping" && f[2] == "max-number":
		if n := atoi(f[3]); n != nil {
			ifc.DHCPSnoopMaxNum = *n
		}
	case line == "spanning-tree edgeport":
		ifc.STPEdgePort = "on"
	case line == "no spanning-tree edgeport":
		ifc.STPEdgePort = "off"
	case line == "spanning-tree edgeport bpdu-guard":
		ifc.STPBPDUGuard = true
	case line == "spanning-tree guard root":
		ifc.STPRootGuard = true
	case len(f) == 4 && f[0] == "channel-group" && f[2] == "mode":
		if n := atoi(f[1]); n != nil {
			ifc.ChannelGroup, ifc.ChannelMode = *n, f[3]
		}
	case line == "no snmp-server enable port-traps link-up-down":
		ifc.NoLinkTraps = true
	case line == "no rate-limit input":
		ifc.rateInOff, ifc.RateLimitInput = true, 0
	case line == "no rate-limit output":
		ifc.rateOutOff, ifc.RateLimitOutput = true, 0
	case (len(f) == 2 || len(f) == 3) && f[0] == "rate-limit" && (f[1] == "input" || f[1] == "output"):
		rate := DefaultRateLimit // printed without a number at the default
		if len(f) == 3 {
			if n := atoi(f[2]); n != nil {
				rate = *n
			}
		}
		if f[1] == "input" && !ifc.rateInOff {
			ifc.RateLimitInput = rate
		}
		if f[1] == "output" && !ifc.rateOutOff {
			ifc.RateLimitOutput = rate
		}
	case len(f) == 4 && f[0] == "storm-control" && f[2] == "packet-rate":
		if n := atoi(f[3]); n != nil {
			if ifc.StormControl == nil {
				ifc.StormControl = map[string]int{}
			}
			ifc.StormControl[f[1]] = *n
		}
	case len(f) == 4 && f[0] == "ip" && f[1] == "service-acl" && f[3] == "in":
		ifc.IPACLIn = f[2]
	case len(f) == 4 && f[0] == "ip" && f[1] == "service-acl" && f[3] == "out":
		ifc.IPACLOut = f[2]
	case len(f) == 4 && f[0] == "mac" && f[1] == "service-acl" && f[3] == "in":
		ifc.MACACLIn = f[2]
	case len(f) == 4 && f[0] == "mac" && f[1] == "service-acl" && f[3] == "out":
		ifc.MACACLOut = f[2]
	case len(f) == 2 && f[0] == "speed-duplex":
		v := f[1]
		ifc.SpeedDuplex = &v
	case len(f) == 3 && f[0] == "switchport" && f[1] == "mode":
		m := f[2]
		ifc.Mode = &m
	case len(f) == 3 && f[0] == "switchport" && f[1] == "mtu":
		ifc.MTU = atoi(f[2])
	case len(f) == 4 && f[0] == "switchport" && f[1] == "access" && f[2] == "vlan":
		ifc.AccessVLAN = atoi(f[3])
	case len(f) == 5 && strings.HasPrefix(line, "switchport trunk native vlan "):
		ifc.NativeVLAN = atoi(f[4])
	case len(f) == 4 && strings.HasPrefix(line, "switchport hybrid pvid "):
		ifc.HybridPVID = atoi(f[3])
	case len(f) >= 6 && strings.HasPrefix(line, "switchport hybrid allowed vlan "):
		ids, err := ParseVLANList(f[5])
		if err != nil {
			break
		}
		switch {
		case f[4] == "remove":
			ifc.HybridRemovedVLANs = append(ifc.HybridRemovedVLANs, ids...)
		case f[4] == "add" && len(f) == 7 && f[6] == "tagged":
			ifc.HybridTaggedVLANs = append(ifc.HybridTaggedVLANs, ids...)
		case f[4] == "add" && len(f) == 7 && f[6] == "untagged":
			ifc.HybridUntaggedVLANs = append(ifc.HybridUntaggedVLANs, ids...)
		}
	case len(f) >= 5 && strings.HasPrefix(line, "switchport trunk allowed vlan "):
		switch f[4] {
		case "all":
			ifc.TrunkAllowedAll = true
		case "add":
			if len(f) >= 6 {
				if ids, err := ParseVLANList(f[5]); err == nil {
					ifc.TrunkAllowedVLANs = append(ifc.TrunkAllowedVLANs, ids...)
				}
			}
		case "remove":
			if len(f) >= 6 {
				if ids, err := ParseVLANList(f[5]); err == nil {
					ifc.TrunkRemovedVLANs = append(ifc.TrunkRemovedVLANs, ids...)
				}
			}
		}
	}
}

// ParseVLANList expands "900,1000-1002,1016" into individual ids.
func ParseVLANList(s string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			return nil, fmt.Errorf("invalid VLAN list %q", s)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				return nil, fmt.Errorf("invalid VLAN list %q", s)
			}
		}
		if a < 1 || b > 4094 {
			return nil, fmt.Errorf("VLAN id out of range in %q", s)
		}
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
	}
	return uniqueSorted(out), nil
}

// FormatVLANList is the inverse of ParseVLANList: {900,1000,1001,1002} ->
// "900,1000-1002".
func FormatVLANList(ids []int) string {
	ids = uniqueSorted(ids)
	var parts []string
	for i := 0; i < len(ids); {
		j := i
		for j+1 < len(ids) && ids[j+1] == ids[j]+1 {
			j++
		}
		if j == i {
			parts = append(parts, strconv.Itoa(ids[i]))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", ids[i], ids[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

// without returns the sorted ids of a that are not in b.
func without(a, b []int) []int {
	drop := map[int]bool{}
	for _, id := range b {
		drop[id] = true
	}
	var out []int
	for _, id := range a {
		if !drop[id] {
			out = append(out, id)
		}
	}
	return uniqueSorted(out)
}

func uniqueSorted(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := append([]int(nil), in...)
	sort.Ints(out)
	n := 1
	for i := 1; i < len(out); i++ {
		if out[i] != out[n-1] {
			out[n] = out[i]
			n++
		}
	}
	return out[:n]
}

// VLANIDs returns the ids in the VLAN database, ascending.
func (rc *RunningConfig) VLANIDs() []int64 {
	ids := make([]int, 0, len(rc.VLANs))
	for id := range rc.VLANs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out
}

// InterfaceNames returns the names of all interface blocks in natural order
// ("ethernet 1/2" before "ethernet 1/10").
func (rc *RunningConfig) InterfaceNames() []string {
	names := make([]string, 0, len(rc.Interfaces))
	for n := range rc.Interfaces {
		names = append(names, n)
	}
	key := func(s string) (string, int) {
		i := strings.LastIndexAny(s, "/ ")
		n, _ := strconv.Atoi(s[i+1:])
		return s[:i+1], n
	}
	sort.Slice(names, func(a, b int) bool {
		pa, na := key(names[a])
		pb, nb := key(names[b])
		if pa != pb {
			return pa < pb
		}
		return na < nb
	})
	return names
}

// VLANUsers returns the interfaces whose configuration refers to the VLAN,
// as untagged VLAN or as a member, in natural order.
func (rc *RunningConfig) VLANUsers(id int) []string {
	var users []string
	for _, name := range rc.InterfaceNames() {
		ifc := rc.Interfaces[name]
		is := func(p *int) bool { return p != nil && *p == id }
		in := func(ids []int) bool {
			for _, v := range ids {
				if v == id {
					return true
				}
			}
			return false
		}
		if is(ifc.AccessVLAN) || is(ifc.NativeVLAN) || is(ifc.HybridPVID) ||
			in(ifc.TrunkAllowedVLANs) || in(ifc.HybridUntaggedVLANs) || in(ifc.HybridTaggedVLANs) ||
			name == fmt.Sprintf("vlan %d", id) && len(ifc.Lines) > 0 {
			users = append(users, name)
		}
	}
	return users
}

// PortChannelIDs returns the port-channels that exist: those with a block of
// their own and those some port is a member of.
func (rc *RunningConfig) PortChannelIDs() []int {
	seen := map[int]bool{}
	for name, ifc := range rc.Interfaces {
		if id, ok := strings.CutPrefix(name, "port-channel "); ok {
			if n, err := strconv.Atoi(id); err == nil {
				seen[n] = true
			}
		}
		if ifc.ChannelGroup != 0 {
			seen[ifc.ChannelGroup] = true
		}
	}
	ids := make([]int, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

// ChannelMembers returns the ports ("1/9") in a port-channel, in port order.
func (rc *RunningConfig) ChannelMembers(id int) []string {
	var out []string
	for _, name := range rc.InterfaceNames() {
		if port, ok := strings.CutPrefix(name, "ethernet "); ok && rc.Interfaces[name].ChannelGroup == id {
			out = append(out, port)
		}
	}
	return out
}

// ParsePortList expands a port list as the switch prints it, "1/9,11-12",
// into port names: 1/9, 1/11, 1/12.
func ParsePortList(s string) []string {
	unit, list, ok := strings.Cut(s, "/")
	if !ok {
		return nil
	}
	nums, err := ParseVLANList(list)
	if err != nil {
		return nil
	}
	out := make([]string, len(nums))
	for i, n := range nums {
		out[i] = unit + "/" + strconv.Itoa(n)
	}
	return out
}
