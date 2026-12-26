// Package fakeswitch is an SSH server that imitates the FS S3900 CLI closely
// enough to exercise the provider. It encodes our assumptions about the real
// switch (see "Unverified" in AGENTS.md); it is not a source of truth.
package fakeswitch

import (
	"crypto/ed25519"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"fmt"
	"io"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

// As printed by the real switch, caret line included.
const invalidInput = "           ^\n% Invalid input detected at '^' marker."

type port struct {
	description string
	mode        string // "" = default (hybrid)
	// pvid is the port's one untagged VLAN: the access VLAN, the trunk
	// native VLAN or the hybrid PVID depending on mode.
	pvid int
	// tagged and untagged are the memberships of the current mode. Trunk
	// mode only uses tagged; a hybrid port starts as untagged member of 1.
	tagged        map[int]bool
	untagged      map[int]bool
	trunkAll      bool     // `switchport trunk allowed vlan all`
	extra         []string // other per-port lines, kept verbatim
	mtu           int
	shutdown      bool
	noNegotiation bool
	powerSave     bool
	channel       int    // port-channel this port is a member of
	channelMode   string // "on" or "auto"
}

// An acl is an IP access list. header is as printed: "IP access-list NAME"
// or "IP access-list extended NAME".
type acl struct {
	header string
	rules  []string
}

// A channel is a port-channel. Its settings are not kept here: the real
// switch shows them on the member ports only.
type channel struct {
	// explicit is set by `interface port-channel N`. A group that came
	// into being through `channel-group N mode auto` goes with its last
	// member.
	explicit bool
}

func (p *port) modeName() string {
	if p.mode == "" {
		return "hybrid"
	}
	return p.mode
}

// Switch is the simulated device.
type Switch struct {
	Hostname string
	Username string
	Password string
	Ports    int
	// PageLines > 0 enables a "---More---" pager until the client sends
	// `terminal length 0`.
	PageLines int
	// NoTerminalLength makes `terminal length 0` an invalid command, to
	// exercise the pager fallback.
	NoTerminalLength bool
	// NoTerminalWidth does the same for `terminal width`, leaving output
	// wrapped at 80 columns.
	NoTerminalWidth bool
	// LoginKeys holds an authorized_keys line per account.
	LoginKeys map[string]string

	mu      sync.Mutex
	vlans   map[int]string
	globals []string // global lines the fake stores verbatim
	// MSTP settings; they exist only in MSTP mode and are discarded on
	// leaving it.
	mstRegion   string
	mstRevision int
	mstVLANs    map[int]map[int]bool
	mstPriority map[int]int
	ports       map[int]*port
	channels    map[int]*channel
	svis        map[int]string // VLAN interfaces: "addr mask", or "" for none
	svis6       map[int]*svi6  // their IPv6 settings
	acls        []*acl
	saves       int
	savedTo     string
	history     []string
	listener    net.Listener
	signer      ssh.Signer
}

func New() *Switch {
	s := &Switch{
		Hostname: "Switch-1",
		Username: "admin",
		Password: "fake",
		Ports:    28,
		vlans:    map[int]string{1: "DefaultVlan"},
		ports:    map[int]*port{},
		channels: map[int]*channel{},
		svis:     map[int]string{1: ""},
		svis6:    map[int]*svi6{},
	}
	for i := 1; i <= s.Ports; i++ {
		s.ports[i] = &port{pvid: 1, tagged: map[int]bool{}, untagged: map[int]bool{1: true}}
	}
	return s
}

// LoadConfig replays a saved config (such as startup1.cfg) through the
// command interpreter. Lines the fake does not model are ignored.
func (s *Switch) LoadConfig(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &shell{sw: s, mode: modeConfig}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue // the switch prints blank lines inside interface blocks
		}
		if strings.HasPrefix(line, "!") {
			st.mode = modeConfig
			continue
		}
		st.config(line)
	}
}

// Saves reports how many times the config was written to startup-config.
func (s *Switch) Saves() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saves
}

// SavedTo reports the file name given at the last save.
func (s *Switch) SavedTo() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.savedTo
}

// History returns every command line received, in order.
func (s *Switch) History() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.history...)
}

// RunningConfig renders the current state in the switch's format.
func (s *Switch) RunningConfig() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.render()
}

func (s *Switch) inMSTP() bool {
	for _, l := range s.globals {
		if l == "spanning-tree mode mstp" {
			return true
		}
	}
	return false
}

// mst handles one line of the `spanning-tree mst configuration` context.
func (s *Switch) mst(line string) string {
	if !s.inMSTP() {
		return "Failed to set name" // seen for `region`; assumed for the rest
	}
	body, no := strings.CutPrefix(line, "no ")
	f := strings.Fields(body)
	switch {
	case len(f) == 2 && f[0] == "region" && !no:
		s.mstRegion = f[1]
	case body == "region" && no:
		s.mstRegion = ""
	case len(f) == 2 && f[0] == "revision" && !no:
		s.mstRevision, _ = strconv.Atoi(f[1])
	case body == "revision" && no:
		s.mstRevision = 0
	case len(f) == 4 && f[0] == "instance" && f[2] == "vlan":
		id, _ := strconv.Atoi(f[1])
		ids, ok := parseList(f[3])
		if !ok {
			return invalidInput
		}
		if s.mstVLANs == nil {
			s.mstVLANs, s.mstPriority = map[int]map[int]bool{}, map[int]int{}
		}
		for _, v := range ids {
			// A VLAN belongs to one instance.
			for _, set := range s.mstVLANs {
				delete(set, v)
			}
			if !no {
				if s.mstVLANs[id] == nil {
					s.mstVLANs[id] = map[int]bool{}
				}
				s.mstVLANs[id][v] = true
			}
		}
		for i, set := range s.mstVLANs {
			if len(set) == 0 {
				delete(s.mstVLANs, i)
				delete(s.mstPriority, i)
			}
		}
		s.dropPortInstances()
	case len(f) == 4 && f[0] == "instance" && f[2] == "priority" && !no:
		id, _ := strconv.Atoi(f[1])
		if s.mstVLANs[id] == nil {
			return "The MSTP " + f[1] + " does not exist"
		}
		s.mstPriority[id], _ = strconv.Atoi(f[3])
	case len(f) == 3 && f[0] == "instance" && f[2] == "priority" && no:
		id, _ := strconv.Atoi(f[1])
		delete(s.mstPriority, id)
	default:
		return invalidInput
	}
	return ""
}

func (s *Switch) render() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("!<Version>0.0.2</Version>")
	w("!")
	for _, l := range s.globals {
		if globalIndent(l) {
			l = " " + l
		}
		w("%s", l)
	}
	if s.inMSTP() {
		w("!")
		w("spanning-tree mst configuration")
		var insts []int
		for id := range s.mstVLANs {
			insts = append(insts, id)
		}
		sort.Ints(insts)
		for _, id := range insts {
			var ids []int
			for v := range s.mstVLANs[id] {
				ids = append(ids, v)
			}
			sort.Ints(ids)
			w(" instance %d vlan %s", id, formatList(ids))
		}
		for _, id := range insts {
			if p, ok := s.mstPriority[id]; ok {
				w(" instance %d priority %d", id, p)
			}
		}
		if s.mstRegion != "" {
			w(" region %s", s.mstRegion)
		}
		if s.mstRevision != 0 {
			w(" revision %d", s.mstRevision)
		}
	}
	w("!")
	for _, a := range s.acls {
		w("%s", a.header)
		for _, r := range a.rules {
			w(" %s", r)
		}
		w("!")
	}
	w("vlan database")
	ids := make([]int, 0, len(s.vlans))
	for id := range s.vlans {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	// As on the real switch: named VLANs one per line with an upper-case
	// keyword, then the unnamed ones collapsed into ranges.
	var unnamed []int
	for _, id := range ids {
		if s.vlans[id] == "" {
			unnamed = append(unnamed, id)
		} else {
			w(" VLAN %d name %s", id, s.vlans[id])
		}
	}
	if len(unnamed) > 0 {
		w(" vlan %s", formatList(unnamed))
	}
	w("!")
	for i := 1; i <= s.Ports; i++ {
		p := s.ports[i]
		w("interface ethernet 1/%d", i)
		if p.description != "" {
			w(" description %s", p.description)
		}
		if p.noNegotiation {
			w(" no negotiation")
		}
		if p.mtu != 0 {
			w(" switchport mtu %d", p.mtu)
		}
		list := func(m map[int]bool, skip int) string {
			var ids []int
			for id := range m {
				if id != skip {
					ids = append(ids, id)
				}
			}
			return formatList(ids)
		}
		switch p.modeName() {
		case "access":
			w(" switchport mode access")
			if p.pvid != 1 {
				w(" switchport access vlan %d", p.pvid)
			}
		case "trunk":
			w(" switchport mode trunk")
			if p.pvid != 1 {
				w(" switchport trunk native vlan %d", p.pvid)
			}
			// The native VLAN is never listed.
			if p.trunkAll {
				w(" switchport trunk allowed vlan all")
			} else {
				if l := list(p.tagged, p.pvid); l != "" {
					w(" switchport trunk allowed vlan add %s", l)
				}
				if p.pvid != 1 && !p.tagged[1] {
					w(" switchport trunk allowed vlan remove 1")
				}
			}
		case "hybrid":
			// The default mode: no mode line, and untagged membership
			// of VLAN 1 is implicit.
			if p.pvid != 1 {
				w(" switchport hybrid pvid %d", p.pvid)
			}
			if l := list(p.untagged, 1); l != "" {
				w(" switchport hybrid allowed vlan add %s untagged", l)
			}
			if l := list(p.tagged, 0); l != "" {
				w(" switchport hybrid allowed vlan add %s tagged", l)
			}
			if !p.untagged[1] && !p.tagged[1] {
				w(" switchport hybrid allowed vlan remove 1")
			}
		}
		for _, l := range p.extra {
			if !hidden(p, l) {
				w(" %s", l)
			}
		}
		w(" ")
		if p.shutdown {
			w(" shutdown")
		}
		if p.powerSave {
			w(" power-save")
		}
		if p.channel != 0 {
			w(" channel-group %d mode %s", p.channel, p.channelMode)
		}
		w("!")
	}
	chans := make([]int, 0, len(s.channels))
	for id := range s.channels {
		chans = append(chans, id)
	}
	sort.Ints(chans)
	for _, id := range chans {
		w("interface port-channel %d", id)
		w("!")
	}
	svis := make([]int, 0, len(s.svis))
	for id := range s.svis {
		svis = append(svis, id)
	}
	sort.Ints(svis)
	for _, id := range svis {
		w("interface vlan %d", id)
		if s.svis[id] != "" {
			w(" ip address %s", s.svis[id])
		}
		for _, l := range s.svis6[id].lines() {
			w(" %s", l)
		}
		w("!")
	}
	w("line vty")
	w("!")
	w("end")
	w("!")
	return b.String()
}

// ------------------------------------------------------------- interpreter

const (
	modeExec = iota
	modeConfig
	modeVLAN
	modeIf
	modeACL
	modeMST
)

type shell struct {
	sw      *Switch
	mode    int
	port    *port
	portNum int
	channel int // set instead of port in `interface port-channel N`
	svi     int // set instead of port in `interface vlan N`
	acl     *acl
	noPager bool
	width   int // output is hard-wrapped here, whatever the pty size
}

func (st *shell) prompt() string {
	suffix := map[int]string{modeExec: "", modeConfig: "(config)", modeVLAN: "(config-vlan)", modeIf: "(config-if)", modeACL: "(config-std-acl)", modeMST: "(config-mstp)"}[st.mode]
	return st.sw.Hostname + suffix + "#"
}

// config handles one line in any config mode and returns the error text, if
// any. The caller holds sw.mu.
func (st *shell) config(line string) string {
	f := strings.Fields(line)
	sw := st.sw
	switch {
	case line == "end":
		st.mode = modeExec
		return ""
	case line == "exit":
		if st.mode == modeConfig {
			st.mode = modeExec
		} else {
			st.mode = modeConfig
		}
		return ""
	case line == "vlan database":
		st.mode = modeVLAN
		return ""
	case line == "spanning-tree mst configuration":
		st.mode = modeMST
		return ""
	case st.mode == modeMST:
		return sw.mst(line)
	case len(f) == 3 && f[0] == "interface" && f[1] == "ethernet":
		unit, num, ok := strings.Cut(f[2], "/")
		n, err := strconv.Atoi(num)
		if !ok || unit != "1" || err != nil || sw.ports[n] == nil {
			return invalidInput
		}
		st.mode, st.port, st.portNum, st.channel, st.svi = modeIf, sw.ports[n], n, 0, 0
		return ""
	case aclCmdRE.MatchString(line):
		m := aclCmdRE.FindStringSubmatch(line)
		header := strings.ToUpper(m[2]) + " access-list " + m[3] + m[4]
		if m[2] != "ip" && m[3] != "" {
			return invalidInput
		}
		if m[2] == "arp" {
			header = "arp access-list " + m[4] // printed in lower case
		}
		idx := -1
		for i, a := range sw.acls {
			if a.header == header {
				idx = i
			}
		}
		if m[1] != "" {
			if idx >= 0 {
				sw.acls = append(sw.acls[:idx], sw.acls[idx+1:]...)
				// The real switch drops a deleted list's bindings.
				if m[2] == "arp" {
					sw.globals = replaceKey(sw.globals, "ip arp inspection filter "+m[4], "")
				}
				for _, p := range sw.ports {
					if p == nil {
						continue
					}
					p.extra = without(without(p.extra, m[2]+" service-acl "+m[4]+" in"), m[2]+" service-acl "+m[4]+" out")
				}
			}
			return ""
		}
		if idx < 0 {
			sw.acls = append(sw.acls, &acl{header: header})
			idx = len(sw.acls) - 1
		}
		st.mode, st.acl = modeACL, sw.acls[idx]
		return ""
	case len(f) == 3 && f[0] == "interface" && f[1] == "vlan":
		n, err := strconv.Atoi(f[2])
		if err != nil || n < 1 || n > 4094 {
			return invalidInput
		}
		if _, ok := sw.svis[n]; !ok {
			sw.svis[n] = ""
		}
		st.mode, st.port, st.portNum, st.channel, st.svi = modeIf, nil, 0, 0, n
		return ""
	case len(f) == 4 && f[0] == "no" && f[1] == "interface" && f[2] == "vlan":
		if n, _ := strconv.Atoi(f[3]); n != 1 {
			delete(sw.svis, n)
			delete(sw.svis6, n)
		}
		return ""
	case len(f) == 3 && f[0] == "interface" && f[1] == "port-channel":
		n, err := strconv.Atoi(f[2])
		if err != nil || n < 1 || n > 26 {
			return invalidInput
		}
		if sw.channels[n] == nil {
			sw.channels[n] = &channel{explicit: true}
		}
		st.mode, st.port, st.portNum, st.channel, st.svi = modeIf, nil, 0, n, 0
		return ""
	case len(f) == 4 && f[0] == "no" && f[1] == "interface" && f[2] == "port-channel":
		n, _ := strconv.Atoi(f[3])
		delete(sw.channels, n)
		for _, p := range sw.ports {
			if p.channel == n {
				p.channel, p.channelMode = 0, ""
			}
		}
		return ""
	}

	switch st.mode {
	case modeACL:
		rule, no := strings.CutPrefix(line, "no ")
		rf := strings.Fields(rule)
		if len(rf) < 2 || (rf[0] != "permit" && rf[0] != "deny") {
			return invalidInput
		}
		// The real switch prints the protocol of an extended rule in
		// upper case.
		if strings.Contains(st.acl.header, " extended ") && len(rf) > 2 {
			switch rf[1] {
			case "tcp", "udp", "icmp":
				rf[1] = strings.ToUpper(rf[1])
			}
		}
		rule = strings.Join(rf, " ")
		st.acl.rules = without(st.acl.rules, rule)
		if !no {
			st.acl.rules = append(st.acl.rules, rule)
		}
		return ""
	case modeVLAN:
		no := f[0] == "no"
		if no {
			f = f[1:]
		}
		if len(f) < 2 || !strings.EqualFold(f[0], "vlan") {
			return invalidInput
		}
		if list, ok := parseList(f[1]); ok && len(list) > 1 && !no && len(f) == 2 {
			for _, id := range list {
				if _, exists := sw.vlans[id]; !exists {
					sw.vlans[id] = ""
				}
			}
			return ""
		}
		id, err := strconv.Atoi(f[1])
		if err != nil || id < 1 || id > 4094 {
			return invalidInput
		}
		if no {
			if id == 1 {
				return "% The default VLAN cannot be deleted."
			}
			if _, ok := sw.vlans[id]; !ok {
				return "% VLAN does not exist."
			}
			delete(sw.vlans, id)
			// Assumption, not observed on the real switch.
			for _, p := range sw.ports {
				delete(p.tagged, id)
				delete(p.untagged, id)
				if p.pvid == id {
					p.pvid = 1
				}
			}
			return ""
		}
		name := sw.vlans[id]
		for i := 2; i+1 < len(f); i++ {
			if f[i] == "name" {
				name = f[i+1]
			}
		}
		if len(f) == 3 || (len(f) > 2 && f[2] != "name" && f[2] != "media" && f[2] != "state") {
			return invalidInput
		}
		sw.vlans[id] = name
		return ""

	case modeIf:
		if st.svi != 0 {
			switch {
			case len(f) == 4 && f[0] == "ip" && f[1] == "address":
				sw.svis[st.svi] = f[2] + " " + f[3]
			case line == "no ip address":
				sw.svis[st.svi] = ""
			case f[0] == "ipv6", len(f) > 1 && f[0] == "no" && f[1] == "ipv6":
				if sw.svis6[st.svi] == nil {
					sw.svis6[st.svi] = &svi6{}
				}
				return sw.svis6[st.svi].command(f)
			default:
				return invalidInput
			}
			return ""
		}
		if st.channel != 0 {
			// Settings of a port-channel land on its members.
			if sw.channels[st.channel] == nil {
				return fmt.Sprintf("Group %d does no exist.", st.channel)
			}
			out := ""
			for n := 1; n <= sw.Ports; n++ {
				if p := sw.ports[n]; p.channel == st.channel {
					st.port, st.portNum = p, n
					if o := st.iface(line, f); o != "" {
						out = o
					}
				}
			}
			st.port, st.portNum = nil, 0
			return out
		}
		return st.iface(line, f)
	}
	if st.mode == modeConfig {
		// Default-on settings: only the negated form is stored and printed.
		if body := strings.TrimPrefix(line, "no "); defaultOnRE.MatchString(body) {
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				if l != "no "+body {
					kept = append(kept, l)
				}
			}
			sw.globals = kept
			if body != line {
				sw.globals = append(sw.globals, line)
			}
			return ""
		}
		// The prompt is the hostname plus the unit number.
		switch {
		case len(f) == 2 && f[0] == "hostname":
			sw.Hostname = f[1] + "-1"
		case line == "no hostname":
			sw.Hostname = "Switch-1"
		}
		if body, no := strings.CutPrefix(line, "no "); strings.HasPrefix(body, "ip igmp snooping ") {
			return sw.igmp(body, no)
		}
		if body, no := strings.CutPrefix(line, "no "); strings.HasPrefix(body, "ipv6 mld snooping ") {
			return sw.mld(body, no)
		}
		if out, ok := sw.voice(line); ok {
			return out
		}
		if out, ok := sw.arp(line); ok {
			return out
		}
		if out, ok := sw.guard(line); ok {
			return out
		}
		// Plain switches that other lines share a prefix with.
		if body := strings.TrimPrefix(line, "no "); body == "ipv6 mld snooping" || body == "ip arp inspection" || body == "ip igmp snooping" || body == "dhcp snooping" || body == "loopback-detect enable" {
			sw.globals = without(sw.globals, body)
			if body == line {
				sw.globals = append(sw.globals, line)
			}
			return ""
		}
		if m := staticMACRE.FindStringSubmatch(line); m != nil {
			// Printed with doubled spaces and the entry's lifetime.
			sw.globals = append(dropMAC(sw.globals, m[1], m[3]), fmt.Sprintf("mac-address-table static %s interface ethernet %s  vlan %s  permanent", m[1], m[2], m[3]))
			return ""
		}
		if m := noStaticMACRE.FindStringSubmatch(line); m != nil {
			sw.globals = dropMAC(sw.globals, m[1], m[2])
			return ""
		}
		if m := monitorRE.FindStringSubmatch(line); m != nil {
			arg := m[4]
			if arg == "" {
				arg = map[string]string{"source": "both", "destination": "untagged"}[m[2]]
			}
			// Sources of one direction are printed as one line with a
			// port list: `... ethernet 1/9,11 rx`.
			prefix := fmt.Sprintf("monitor session %s %s interface ethernet ", m[1], m[2])
			_, num, _ := strings.Cut(m[3], "/")
			n, _ := strconv.Atoi(num)
			ports := map[int]bool{n: true}
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				rest, ok := strings.CutPrefix(l, prefix)
				if !ok {
					kept = append(kept, l)
					continue
				}
				f := strings.Fields(rest)
				_, list, _ := strings.Cut(f[0], "/")
				old, _ := parseList(list)
				if m[2] == "destination" {
					continue // one destination
				}
				if f[1] != arg {
					// Another direction: keep it, minus this port.
					var others []int
					for _, o := range old {
						if o != n {
							others = append(others, o)
						}
					}
					if len(others) > 0 {
						kept = append(kept, prefix+"1/"+formatList(others)+" "+f[1])
					}
					continue
				}
				for _, o := range old {
					ports[o] = true
				}
			}
			var all []int
			for p := range ports {
				all = append(all, p)
			}
			sort.Ints(all)
			sw.globals = append(kept, prefix+"1/"+formatList(all)+" "+arg)
			return ""
		}
		if m := noMonitorRE.FindStringSubmatch(line); m != nil {
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				if !strings.HasPrefix(l, "monitor session "+m[1]+" ") {
					kept = append(kept, l)
				}
			}
			sw.globals = kept
			return ""
		}
		if line == "spanning-tree mode rstp" || line == "spanning-tree mode stp" {
			sw.mstRegion, sw.mstRevision, sw.mstVLANs, sw.mstPriority = "", 0, nil, nil
			sw.dropPortInstances()
		}
		if line == "spanning-tree mode rstp" {
			line = "no spanning-tree mode" // the default is not printed
		}
		if m := snoopVLANRE.FindStringSubmatch(line); m != nil {
			// Printed as one line with a merged list.
			var ids []int
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				if v, ok := strings.CutPrefix(l, "dhcp snooping vlan "); ok {
					ids, _ = parseList(v)
					continue
				}
				kept = append(kept, l)
			}
			sw.globals = kept
			n, _ := strconv.Atoi(m[2])
			set := map[int]bool{}
			for _, id := range ids {
				set[id] = true
			}
			set[n] = m[1] == ""
			var parts []string
			for id := 1; id <= 4094; id++ {
				if set[id] {
					parts = append(parts, strconv.Itoa(id))
				}
			}
			if len(parts) > 0 {
				sw.globals = append(sw.globals, "dhcp snooping vlan "+strings.Join(parts, ","))
			}
			return ""
		}
		if m := trapTargetRE.FindStringSubmatch(line); m != nil {
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				if !strings.HasPrefix(l, "snmp-server trap target-address "+m[2]+" ") {
					kept = append(kept, l)
				}
			}
			sw.globals = kept
			switch {
			case m[1] != "" && m[3] != "":
				return invalidInput
			case m[1] != "":
			case m[3] == "":
				return "% Incomplete command."
			default:
				version, port := "1", "162"
				if m[4] != "" {
					version = m[4]
				}
				if m[5] != "" {
					port = m[5]
				}
				sw.globals = append(sw.globals, fmt.Sprintf("snmp-server trap target-address %s %s version %s udp-port %s", m[2], m[3], version, port))
			}
			return ""
		}
		if m := usmUserRE.FindStringSubmatch(line); m != nil {
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				if !strings.HasPrefix(l, "snmp-server usm-user "+m[2]+" ") {
					kept = append(kept, l)
				}
			}
			sw.globals = kept
			switch {
			case m[1] != "" && m[3] == "v3":
			case m[1] == "" && usmClearRE.MatchString(m[3]):
				// The real keys are derived from the password and the
				// engine ID; these only depend on the password.
				c := usmClearRE.FindStringSubmatch(m[3])
				if len(c[3]) < 8 || (c[4] != "" && len(c[5]) < 8) {
					return `% Invalid parameter value/range. Type "?" to get more detail information.`
				}
				l := fmt.Sprintf("snmp-server usm-user %s %s v3 encrypted auth %s %s", m[2], c[1], c[2], fakeKey(c[2], c[3]))
				if c[4] != "" {
					l += fmt.Sprintf(" priv %s %s", c[4], fakeKey(c[2], c[5]))
				}
				sw.globals = append(sw.globals, l)
			case m[1] == "" && strings.Contains(m[3], " v3 encrypted auth "):
				sw.globals = append(sw.globals, line)
			default:
				return invalidInput
			}
			return ""
		}
		if m := noViewRE.FindStringSubmatch(line); m != nil {
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				if !strings.HasPrefix(l, "snmp-server view "+m[1]+" ") {
					kept = append(kept, l)
				}
			}
			sw.globals = kept
			return ""
		}
		if m := userCmdRE.FindStringSubmatch(line); m != nil {
			return sw.user(m[1] != "", m[2], m[3])
		}
		if m := mgmtClientRE.FindStringSubmatch(line); m != nil {
			// A single address is stored as a range of one; removal
			// takes the start address only.
			key := "management " + m[2] + "-client " + m[3]
			kept := sw.globals[:0]
			for _, l := range sw.globals {
				if !strings.HasPrefix(l, key+" ") {
					kept = append(kept, l)
				}
			}
			sw.globals = kept
			switch {
			case m[1] != "" && m[4] != "":
				return invalidInput
			case m[1] == "" && m[4] == "":
				sw.globals = append(sw.globals, key+" "+m[3])
			case m[1] == "":
				sw.globals = append(sw.globals, key+" "+m[4])
			}
			return ""
		}
		if name, ok := strings.CutPrefix(line, "no snmp-server community "); ok {
			found := false
			for _, l := range sw.globals {
				found = found || strings.HasPrefix(l, "snmp-server community "+name+" ")
			}
			if !found {
				return "Failed to disable SNMP community"
			}
		}
		if out, ok := verbatim(&sw.globals, globalLineRE, line); ok {
			return out
		}
	}
	return invalidInput
}

// Lines the fake stores verbatim, modelled on what the real running-config
// contains. A line with the same key replaces the earlier one; `no <line>`
// and `no <key>` remove it.
var (
	globalLineRE = regexp.MustCompile(`^(ntp server \S+|ntp client|sntp server \S+|sntp poll|clock timezone-predefined|dns server \S+|dns domain-lookup|dns domain|management ip address|snmp-server system-location|snmp-server system-contact|snmp-server community \S+|logging server address \S+|ip ssh server enable|lldp system-name|jumbo frame|hostname|ip route \S+ \S+ \S+|loopback-detect (?:packet-interval|recovery-interval)|spanning-tree (?:priority|hello-time|max-age|forward-time|mode)|lldp timer (?:msg-tx-interval|reinit-delay|tx-delay)|lldp msg-tx-hold|lldp notification-interval|snmp-server view \S+ \S+|snmp-server group \S+ v3 (?:noauth|auth|priv))( .+)?$`)
	defaultOnRE  = regexp.MustCompile(`^(logging on|spanning-tree enable|service (http|https|telnet) enable|snmp-server enable)$`)
	portLineRE   = regexp.MustCompile(`^(capabilities \S+|flowcontrol|speed-duplex|lldp tlv \S+ \S+|storm-control \S+|port security max-mac-count|port security action|loopback-detect enable|spanning-tree path-cost|spanning-tree port-priority|spanning-tree link-type|dhcp snooping trust|dhcp snooping max-number)( .+)?$`)
)

var (
	staticMACRE   = regexp.MustCompile(`^mac-address-table static (\S+) interface ethernet (\S+) vlan (\d+)$`)
	noStaticMACRE = regexp.MustCompile(`^no mac-address-table static (\S+) vlan (\d+)$`)
	monitorRE     = regexp.MustCompile(`^monitor session (\d) (source|destination) interface ethernet (\S+)(?: (\S+))?$`)
	noMonitorRE   = regexp.MustCompile(`^no monitor session (\d)$`)
)

func dropMAC(lines []string, mac, vlan string) []string {
	kept := lines[:0]
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) >= 8 && f[0] == "mac-address-table" && strings.EqualFold(f[2], mac) && f[7] == vlan {
			continue
		}
		kept = append(kept, l)
	}
	return kept
}

var (
	snoopVLANRE  = regexp.MustCompile(`^(no )?dhcp snooping vlan (\d+)$`)
	trapTargetRE = regexp.MustCompile(`^(no )?snmp-server trap target-address (\S+)(?: (\S+)(?: version (1|2c))?(?: udp-port (\d+))?)?$`)
)

var portInstanceRE = regexp.MustCompile(`^(no )?spanning-tree instance (\d+) (path-cost|port-priority)(?: (\d+))?$`)

// dropPortInstances removes the per-port settings of MSTP instances that
// no longer exist, as the real switch does.
func (s *Switch) dropPortInstances() {
	for _, p := range s.ports {
		kept := p.extra[:0]
		for _, l := range p.extra {
			if m := portInstanceRE.FindStringSubmatch(l); m != nil && m[2] != "0" {
				if id, _ := strconv.Atoi(m[2]); s.mstVLANs[id] == nil {
					continue
				}
			}
			kept = append(kept, l)
		}
		p.extra = kept
	}
}

// IGMP snooping options, as seen on the real switch: two switches that are
// on by default and print only when off, flags, numbers that print only
// away from their defaults, and per VLAN the same kinds plus two lists.
// `no ip igmp snooping vlan N` leaves the VLAN's option lines alone.
var (
	igmpDefaultOn = map[string]bool{"querier": true, "discard-unknown": true}
	igmpFlags     = map[string]bool{"proxy-reporting": true, "router-alert-option-check": true, "tcn-flood": true, "tcn-query-solicit": true, "version-exclusive": true}
	igmpValues    = map[string]string{"version": "2", "mrouter-aging-interval": "300", "unsolicited-report-interval": "400", "priority": "", "mrouter-forward-mode": ""}
	igmpVLANFlags = map[string]bool{"fast-leave": true, "general-query-suppression": true, "mrd": true, "version-exclusive": true}
	igmpVLANVals  = map[string]string{"version": "", "query-interval": "125", "query-max-response-time": "100", "last-member-query-interval": "10",
		"last-member-query-count": "2", "proxy-address": "", "proxy-reporting": ""}
	igmpVLANListRE = regexp.MustCompile(`^(mrouter interface (ethernet \d+/\d+|port-channel \d+)|static-group \d+\.\d+\.\d+\.\d+ interface (ethernet \d+/\d+|port-channel \d+))$`)
)

func (s *Switch) igmp(body string, no bool) string {
	const base = "ip igmp snooping "
	// set replaces the line starting with key by key+" "+value (or key
	// alone); an empty line just removes it.
	set := func(key, line string) {
		// The per-VLAN switch `... vlan N` is a prefix of its options.
		exact := strings.HasPrefix(key, base+"vlan ") && len(strings.Fields(key)) == 5
		kept := s.globals[:0]
		for _, l := range s.globals {
			if l != key && (exact || !strings.HasPrefix(l, key+" ")) {
				kept = append(kept, l)
			}
		}
		s.globals = kept
		if line != "" {
			s.globals = append(s.globals, line)
		}
	}
	value := func(key string, f []string, def string) string {
		switch {
		case no && len(f) == 0:
			set(key, "")
		case !no && len(f) == 1:
			set(key, "")
			if f[0] != def {
				set(key, key+" "+f[0])
			}
		default:
			return "% Incomplete command."
		}
		return ""
	}
	flag := func(key string) string {
		set(key, "")
		if !no {
			set(key, key)
		}
		return ""
	}
	f := strings.Fields(strings.TrimPrefix(body, base))
	if f[0] != "vlan" {
		key := base + f[0]
		def, isValue := igmpValues[f[0]]
		switch {
		case igmpDefaultOn[f[0]] && len(f) == 1:
			s.globals = without(s.globals, "no "+key)
			if no {
				s.globals = append(s.globals, "no "+key)
			}
			return ""
		case igmpFlags[f[0]] && len(f) == 1:
			return flag(key)
		case isValue:
			return value(key, f[1:], def)
		}
		return invalidInput
	}
	if len(f) < 2 {
		return "% Incomplete command."
	}
	if id, err := strconv.Atoi(f[1]); err != nil || id < 1 || id > 4094 {
		return invalidInput
	}
	vkey := base + "vlan " + f[1]
	if len(f) == 2 {
		return flag(vkey)
	}
	key := vkey + " " + f[2]
	rest := strings.Join(f[2:], " ")
	def, isValue := igmpVLANVals[f[2]]
	switch {
	case igmpVLANFlags[f[2]] && len(f) == 3:
		return flag(key)
	case isValue:
		return value(key, f[3:], def)
	case igmpVLANListRE.MatchString(rest):
		s.globals = without(s.globals, vkey+" "+rest)
		if !no {
			s.globals = append(s.globals, vkey+" "+rest)
		}
		return ""
	}
	return invalidInput
}

var (
	usmUserRE = regexp.MustCompile(`^(no )?snmp-server usm-user (\S+) (.+)$`)
	// <group> v3 auth <proto> <password> [priv <proto> <password>]
	usmClearRE = regexp.MustCompile(`^(\S+) v3 auth (md5|sha) (\S+)(?: priv (des56|3des|aes128|aes192|aes256) (\S+))?$`)
	noViewRE   = regexp.MustCompile(`^no snmp-server view (\S+)$`)
)

var (
	userCmdRE    = regexp.MustCompile(`^(no )?username (\S+)(?: (.+))?$`)
	mgmtClientRE = regexp.MustCompile(`^(no )?management (http|snmp|telnet)-client (\S+)(?: (\S+))?$`)
)

// user imitates `username NAME ...`: the account's lines are kept in the
// order the real switch prints them (privilege, then password), an account
// made without a password gets `nopassword`, and removing one that does
// not exist is an error.
func (sw *Switch) user(negate bool, name, rest string) string {
	prefix := "username " + name + " "
	var priv, pass string
	exists := false
	kept := sw.globals[:0]
	for _, l := range sw.globals {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			exists = true
			if strings.HasPrefix(v, "privilege ") {
				priv = v
			} else {
				pass = v
			}
			continue
		}
		kept = append(kept, l)
	}
	sw.globals = kept
	f := strings.Fields(rest)
	switch {
	case negate && rest == "" && !exists:
		return "92537607:Failed:No available entry for user name."
	case negate && rest == "":
		return ""
	case !negate && len(f) == 2 && f[0] == "privilege":
		priv = rest
	case !negate && len(f) == 3 && f[0] == "password" && f[1] == "7" && len(f[2]) == 32:
		pass = rest
	case !negate && rest == "nopassword":
		pass = rest
	default:
		if exists {
			sw.globals = append(sw.globals, prefix+priv, prefix+pass)
		}
		return invalidInput
	}
	if priv == "" {
		priv = "privilege 0" // a guess: never seen, the provider always sets it
	}
	if pass == "" {
		pass = "nopassword"
	}
	sw.globals = append(sw.globals, prefix+priv, prefix+pass)
	return ""
}

var (
	capabilityRE = regexp.MustCompile(`^(no )?capabilities (10half|10full|100half|100full|1000full|flowcontrol|symmetric)$`)
	lldpTLVRE    = regexp.MustCompile(`^(no )?lldp tlv ((?:basic|med|8021-org-specific|8023-org-specific) [a-z0-9-]+)$`)
)

var serviceACLRE = regexp.MustCompile(`^(no )?(ip|mac) service-acl (\S+) (in|out)$`)

var aclCmdRE = regexp.MustCompile(`^(no )?(ip|mac|arp) access-list (extended )?(\S+)$`)

var rateLimitRE = regexp.MustCompile(`^(no )?rate-limit (input|output)(?: (\d+))?$`)

func fakeKey(proto, password string) string {
	if proto == "md5" {
		return fmt.Sprintf("%x", md5.Sum([]byte(password)))
	}
	return fmt.Sprintf("%x", sha1.Sum([]byte(password)))
}

func without(lines []string, drop string) []string {
	kept := lines[:0]
	for _, l := range lines {
		if l != drop {
			kept = append(kept, l)
		}
	}
	return kept
}

func verbatim(store *[]string, re *regexp.Regexp, line string) (string, bool) {
	body, negate := strings.CutPrefix(line, "no ")
	m := re.FindStringSubmatch(body)
	if m == nil {
		return "", false
	}
	key := m[1]
	kept := (*store)[:0]
	for _, l := range *store {
		if l != key && !strings.HasPrefix(l, key+" ") {
			kept = append(kept, l)
		}
	}
	*store = kept
	if !negate {
		// The real switch prints free-text values that contain spaces
		// in double quotes.
		switch {
		case strings.HasPrefix(key, "logging server address ") && body == key:
			body += " port 514" // the default port is printed
		case strings.HasPrefix(key, "snmp-server community ") && body == key:
			body += " ro"
		}
		if rest := strings.TrimPrefix(body, key+" "); strings.HasPrefix(key, "snmp-server system-") && strings.Contains(rest, " ") && !strings.HasPrefix(rest, `"`) {
			body = key + ` "` + rest + `"`
		}
		*store = append(*store, body)
	}
	return "", true
}

func (st *shell) iface(line string, f []string) string {
	p, sw := st.port, st.sw
	vlan := func(s string) (int, string) {
		id, err := strconv.Atoi(s)
		if err != nil {
			return 0, invalidInput
		}
		if id < 1 || id > 4094 {
			return 0, invalidInput
		}
		// The real switch creates a missing VLAN implicitly.
		if _, ok := sw.vlans[id]; !ok {
			sw.vlans[id] = ""
		}
		return id, ""
	}
	if out, ok := st.portExtra(line); ok {
		return out
	}
	if out, ok := st.rmonPort(line); ok {
		return out
	}
	switch {
	case f[0] == "description" && len(f) > 1:
		p.description = strings.TrimSpace(strings.TrimPrefix(line, "description"))
	case line == "no description":
		p.description = ""
	case line == "shutdown":
		p.shutdown = true
	case line == "no shutdown":
		p.shutdown = false
	case line == "negotiation":
		p.noNegotiation = false
	case line == "no negotiation":
		p.noNegotiation = true
	case line == "power-save":
		p.powerSave = true
	case line == "no power-save":
		p.powerSave = false
	case line == "no switchport mtu":
		p.mtu = 0
	case len(f) == 3 && f[0] == "switchport" && f[1] == "mtu":
		n, err := strconv.Atoi(f[2])
		if err != nil || n < 1500 || n > 9216 {
			return invalidInput
		}
		p.mtu = n
	case len(f) == 3 && f[0] == "switchport" && f[1] == "mode":
		if f[2] != "access" && f[2] != "trunk" && f[2] != "hybrid" {
			return invalidInput
		}
		// As observed on the real switch: the port keeps its PVID and
		// the memberships of the mode being left are dropped. A hybrid
		// port becomes an untagged member of its PVID only.
		if f[2] != p.modeName() {
			p.tagged, p.untagged, p.trunkAll = map[int]bool{}, map[int]bool{}, false
			if f[2] == "hybrid" {
				p.untagged[p.pvid] = true
			}
		}
		p.mode = f[2]
	case strings.HasPrefix(line, "switchport trunk ") && p.modeName() != "trunk",
		strings.HasPrefix(line, "switchport access ") && p.modeName() != "access",
		strings.HasPrefix(line, "switchport hybrid ") && p.modeName() != "hybrid":
		return fmt.Sprintf("Port mode mismatch, port %d", st.portNum)
	case len(f) == 4 && f[0] == "switchport" && f[1] == "access" && f[2] == "vlan":
		id, msg := vlan(f[3])
		if msg != "" {
			return msg
		}
		p.pvid = id
	case len(f) == 5 && strings.HasPrefix(line, "switchport trunk native vlan "):
		id, msg := vlan(f[4])
		if msg != "" {
			return msg
		}
		// The previous native VLAN stays on as a tagged member.
		if id != p.pvid {
			p.tagged[p.pvid] = true
		}
		p.pvid = id
	case len(f) == 4 && strings.HasPrefix(line, "switchport hybrid pvid "):
		id, msg := vlan(f[3])
		if msg != "" {
			return msg
		}
		p.pvid = id
	case line == "switchport trunk allowed vlan all":
		p.trunkAll = true
	case line == "no switchport trunk allowed vlan":
		// Back to the default membership: VLAN 1 only.
		p.trunkAll, p.tagged = false, map[int]bool{1: true}
	case len(f) == 6 && strings.HasPrefix(line, "switchport trunk allowed vlan ") && (f[4] == "add" || f[4] == "remove"):
		ids, ok := parseList(f[5])
		if !ok {
			return invalidInput
		}
		for _, id := range ids {
			if p.trunkAll {
				break // silently ignored while "all" is in effect
			}
			if f[4] == "remove" {
				delete(p.tagged, id) // no effect on the native VLAN
				continue
			}
			if _, exists := sw.vlans[id]; !exists {
				sw.vlans[id] = ""
			}
			p.tagged[id] = true
		}
	case len(f) >= 6 && strings.HasPrefix(line, "switchport hybrid allowed vlan "):
		ids, ok := parseList(f[5])
		switch {
		case !ok:
			return invalidInput
		case f[4] == "remove" && len(f) == 6:
			for _, id := range ids {
				delete(p.tagged, id)
				delete(p.untagged, id)
			}
		case f[4] == "add" && len(f) == 7 && (f[6] == "tagged" || f[6] == "untagged"):
			for _, id := range ids {
				if _, exists := sw.vlans[id]; !exists {
					sw.vlans[id] = ""
				}
				delete(p.tagged, id)
				delete(p.untagged, id)
				if f[6] == "tagged" {
					p.tagged[id] = true
				} else {
					p.untagged[id] = true
				}
			}
		default:
			return invalidInput
		}
	case len(f) == 4 && f[0] == "channel-group" && f[2] == "mode" && (f[3] == "on" || f[3] == "auto"):
		n, err := strconv.Atoi(f[1])
		if err != nil || n < 1 || n > 26 {
			return invalidInput
		}
		ch := sw.channels[n]
		kind := ""
		for _, other := range sw.ports {
			if other != p && other.channel == n {
				kind = other.channelMode
			}
		}
		switch {
		case f[3] == "on" && ch == nil:
			return fmt.Sprintf("Failed to add ethernet 1/%d to channel-group %d", st.portNum, n)
		case f[3] == "on" && kind == "auto":
			return fmt.Sprintf("Add interface into dynamic Channel-group %d fail by static mode.", n)
		case f[3] == "auto" && kind == "on":
			return fmt.Sprintf("Add interface into static Channel-group %d fail by dynamic mode.", n)
		}
		if ch == nil {
			sw.channels[n] = &channel{}
		}
		p.channel, p.channelMode = n, f[3]
	case line == "spanning-tree edgeport", line == "no spanning-tree edgeport", line == "spanning-tree edgeport auto":
		// Three states; the default, auto, prints nothing.
		p.extra = without(without(p.extra, "spanning-tree edgeport"), "no spanning-tree edgeport")
		if f[len(f)-1] != "auto" {
			p.extra = append(p.extra, line)
		}
	case line == "spanning-tree edgeport bpdu-guard", line == "spanning-tree guard root":
		p.extra = append(without(p.extra, line), line)
	case line == "no spanning-tree edgeport bpdu-guard", line == "no spanning-tree guard root":
		p.extra = without(p.extra, strings.TrimPrefix(line, "no "))
	case line == "port security", line == "no port security":
		p.extra = without(p.extra, "port security")
		if f[0] != "no" {
			p.extra = append(p.extra, line)
		}
	case line == "no channel-group":
		n := p.channel
		p.channel, p.channelMode = 0, ""
		if n != 0 {
			p.description = "" // seen on the real switch
			left := 0
			for _, other := range sw.ports {
				if other.channel == n {
					left++
				}
			}
			if ch := sw.channels[n]; ch != nil && !ch.explicit && left == 0 {
				delete(sw.channels, n)
			}
		}
	case line == "snmp-server enable port-traps link-up-down", line == "no snmp-server enable port-traps link-up-down":
		// On by default; only the negated form is printed.
		p.extra = without(p.extra, "no snmp-server enable port-traps link-up-down")
		if f[0] == "no" {
			p.extra = append(p.extra, line)
		}
	case rateLimitRE.MatchString(line):
		// The rate survives `no rate-limit`: the switch then prints the
		// rate and the `no` line. The default rate prints no number, and
		// nothing at all while off.
		m := rateLimitRE.FindStringSubmatch(line)
		key := "rate-limit " + m[2]
		rate, kept := "1000000", p.extra[:0]
		for _, l := range p.extra {
			switch {
			case l == key || l == "no "+key:
			case strings.HasPrefix(l, key+" "):
				rate = strings.TrimPrefix(l, key+" ")
			default:
				kept = append(kept, l)
			}
		}
		p.extra = kept
		if m[3] != "" {
			rate = m[3]
		}
		off := m[1] != ""
		switch {
		case rate != "1000000":
			p.extra = append(p.extra, key+" "+rate)
		case !off:
			p.extra = append(p.extra, key)
		}
		if off && rate != "1000000" {
			p.extra = append(p.extra, "no "+key)
		}
	case capabilityRE.MatchString(line):
		// Printed only where the port differs from its defaults. On the
		// copper ports the speeds are on and the other two off; what
		// the SFP+ ports default to is not known, so there the fake
		// prints whatever is switched on.
		m := capabilityRE.FindStringSubmatch(line)
		on, offLine := "capabilities "+m[2], "no capabilities "+m[2]
		had := false
		for _, l := range p.extra {
			had = had || l == on || l == offLine
		}
		p.extra = without(without(p.extra, on), offLine)
		defaultOn := st.portNum <= 24 && m[2] != "flowcontrol" && m[2] != "symmetric"
		switch {
		case had:
		case m[1] == "" && !defaultOn:
			p.extra = append(p.extra, on)
		case m[1] != "" && defaultOn:
			p.extra = append(p.extra, offLine)
		}
	case line == "lldp notification", line == "no lldp notification":
		p.extra = without(p.extra, "no lldp notification")
		if line != "lldp notification" {
			p.extra = append(p.extra, line)
		}
	case lldpTLVRE.MatchString(line):
		m := lldpTLVRE.FindStringSubmatch(line)
		names := []string{m[2]}
		if m[2] == "med med-cap" {
			names = append(names, "med ext-power") // they go together
		}
		if m[2] == "med ext-power" && m[1] == "" {
			return "Failed to configure the MED TLVs." // no PoE here
		}
		for _, n := range names {
			p.extra = without(p.extra, "no lldp tlv "+n)
			if m[1] != "" {
				p.extra = append(p.extra, "no lldp tlv "+n)
			}
		}
	case line == "spanning-tree port disable", line == "spanning-tree port enable":
		p.extra = without(p.extra, "spanning-tree port disable")
		if line == "spanning-tree port disable" {
			p.extra = append(p.extra, line)
		}
	case line == "lldp disable", strings.HasPrefix(line, "lldp enable "):
		kept := p.extra[:0]
		for _, l := range p.extra {
			if l != "lldp disable" && !strings.HasPrefix(l, "lldp enable ") {
				kept = append(kept, l)
			}
		}
		p.extra = kept
		switch line {
		case "lldp enable txrx": // the default, not printed
		case "lldp disable", "lldp enable rxonly", "lldp enable txonly":
			p.extra = append(p.extra, line)
		default:
			return invalidInput
		}
	case portInstanceRE.MatchString(line):
		// Cost and priority inside an MSTP instance, which must exist.
		m := portInstanceRE.FindStringSubmatch(line)
		id, _ := strconv.Atoi(m[2])
		if id != 0 && sw.mstVLANs[id] == nil {
			return "The MSTP " + m[2] + " does not exist"
		}
		key := "spanning-tree instance " + m[2] + " " + m[3]
		had := ""
		kept := p.extra[:0]
		for _, l := range p.extra {
			if v, ok := strings.CutPrefix(l, key+" "); ok {
				had = v
			} else {
				kept = append(kept, l)
			}
		}
		p.extra = kept
		// Seen on the real switch: the cost can be set on any port, but
		// only reset on one that is in a VLAN of the instance.
		if m[1] != "" && m[3] == "path-cost" && id != 0 {
			member := p.trunkAll
			for v := range sw.mstVLANs[id] {
				member = member || p.pvid == v || p.tagged[v] || p.untagged[v]
			}
			if !member {
				p.extra = append(p.extra, key+" "+had)
				return "Failed to set MSTP cost on ethernet 1/" + strconv.Itoa(st.portNum)
			}
		}
		switch {
		case m[1] != "" && m[4] == "":
		case m[1] == "" && m[4] != "":
			if !(m[3] == "port-priority" && m[4] == "128") {
				p.extra = append(p.extra, line)
			}
		default:
			return "% Incomplete command."
		}
	case line == "spanning-tree port-priority 128", line == "spanning-tree link-type auto":
		// Named defaults print nothing.
		f := strings.Fields(line)
		_, _ = verbatim(&p.extra, portLineRE, "no "+f[0]+" "+f[1])
	case serviceACLRE.MatchString(line):
		m := serviceACLRE.FindStringSubmatch(line)
		if m[1] != "" {
			p.extra = without(p.extra, strings.TrimPrefix(line, "no "))
			return ""
		}
		found := false
		for _, a := range sw.acls {
			if strings.HasPrefix(a.header, strings.ToUpper(m[2])+" ") && strings.HasSuffix(a.header, " "+m[3]) {
				found = true
			}
		}
		if !found {
			// The MAC wording is a guess; only the IP one was seen.
			return "Failed to enable " + map[string]string{"in": "ingress", "out": "egress"}[m[4]] + " " + strings.ToUpper(m[2]) + " access-group on eth 1/" + strconv.Itoa(st.portNum) + ".\r\n"
		}
		kept := p.extra[:0]
		for _, l := range p.extra {
			if !(strings.HasPrefix(l, m[2]+" service-acl ") && strings.HasSuffix(l, " "+m[4])) {
				kept = append(kept, l)
			}
		}
		p.extra = append(kept, line)
	default:
		if out, ok := verbatim(&p.extra, portLineRE, line); ok {
			return out
		}
		return invalidInput
	}
	return ""
}

func parseList(s string) ([]int, bool) {
	var out []int
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			return nil, false
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				return nil, false
			}
		}
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
	}
	return out, true
}

func formatList(ids []int) string {
	sort.Ints(ids)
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

// -------------------------------------------------------------- SSH server

// Start listens on addr ("127.0.0.1:0" for an ephemeral port).
func (s *Switch) Start(addr string) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if s.signer, err = ssh.NewSignerFromKey(priv); err != nil {
		return err
	}
	if s.listener, err = net.Listen("tcp", addr); err != nil {
		return err
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == s.Username && string(pass) == s.Password {
				return nil, nil
			}
			return nil, fmt.Errorf("access denied")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			line, ok := s.LoginKeys[c.User()]
			if ok {
				if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil && string(k.Marshal()) == string(key.Marshal()) {
					return nil, nil
				}
			}
			return nil, fmt.Errorf("access denied")
		},
	}
	cfg.AddHostKey(s.signer)
	go func() {
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				return
			}
			go s.serve(conn, cfg)
		}
	}()
	return nil
}

// loginKeys prints keys as the real switch does: broken at 78 characters
// whatever the terminal width, a space after each piece, and a stray carriage
// return at the end of the key.
func (s *Switch) loginKeys() string {
	var users []string
	for u := range s.LoginKeys {
		users = append(users, u)
	}
	sort.Strings(users)
	var b strings.Builder
	for _, u := range users {
		b.WriteString(u + ":\n")
		k := s.LoginKeys[u]
		for ; len(k) > 78; k = k[78:] {
			b.WriteString(k[:78] + " \n")
		}
		b.WriteString(k + "\r \n\n")
	}
	return b.String()
}

func (s *Switch) Close() {
	if s.listener != nil {
		s.listener.Close()
	}
}

// Addr returns host and port of the listener.
func (s *Switch) Addr() (string, int) {
	a := s.listener.Addr().(*net.TCPAddr)
	return a.IP.String(), a.Port
}

// HostKey returns the server key in authorized_keys format.
func (s *Switch) HostKey() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.signer.PublicKey())))
}

func (s *Switch) serve(conn net.Conn, cfg *ssh.ServerConfig) {
	defer conn.Close()
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range creqs {
				switch r.Type {
				case "pty-req":
					_ = r.Reply(true, nil)
				case "shell":
					_ = r.Reply(true, nil)
					go func() {
						s.interact(ch)
						ch.Close()
					}()
				default:
					// Like the real switch: no `ssh host command`.
					_ = r.Reply(false, nil)
				}
			}
		}()
	}
}

// readLine echoes typed characters and returns at carriage return.
func readLine(ch io.ReadWriter, echo bool) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := ch.Read(b); err != nil {
			return "", err
		}
		switch b[0] {
		case '\r', '\n':
			_, _ = ch.Write([]byte("\r\n"))
			return string(line), nil
		default:
			line = append(line, b[0])
			if echo {
				_, _ = ch.Write(b)
			}
		}
	}
}

func (s *Switch) interact(ch ssh.Channel) {
	st := &shell{sw: s, width: 80}
	out := func(text string) bool {
		var lines []string
		for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			for len(l) > st.width {
				lines = append(lines, l[:st.width])
				l = l[st.width:]
			}
			lines = append(lines, l)
		}
		for i, l := range lines {
			if s.PageLines > 0 && !st.noPager && i > 0 && i%s.PageLines == 0 {
				_, _ = ch.Write([]byte("---More---"))
				b := make([]byte, 1)
				if _, err := ch.Read(b); err != nil {
					return false
				}
				_, _ = ch.Write([]byte("\r          \r"))
			}
			_, _ = ch.Write([]byte(l + "\r\n"))
		}
		return true
	}

	_, _ = ch.Write([]byte("\r\n      CLI session with the " + s.Hostname + " is opened.\r\n      To end the CLI session, enter [Exit].\r\n\r\n"))
	for {
		_, _ = ch.Write([]byte(st.prompt()))
		line, err := readLine(ch, true)
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		s.mu.Lock()
		s.history = append(s.history, line)
		s.mu.Unlock()

		if st.mode != modeExec {
			// Leaving MSTP mode asks first, and takes one key, no Enter.
			if line == "spanning-tree mode rstp" || line == "spanning-tree mode stp" {
				s.mu.Lock()
				mstp := false
				for _, l := range s.globals {
					mstp = mstp || l == "spanning-tree mode mstp"
				}
				s.mu.Unlock()
				if mstp {
					_, _ = ch.Write([]byte("  The configurations specific for MSTP mode will be lost. Continue <y/n>? "))
					key := make([]byte, 1)
					if _, err := ch.Read(key); err != nil {
						return
					}
					_, _ = ch.Write(append(key, '\r', '\n'))
					if key[0] != 'y' {
						continue
					}
				}
			}
			s.mu.Lock()
			msg := st.config(line)
			s.mu.Unlock()
			if msg != "" {
				out(msg)
			}
			// Any change to the Telnet client list ends the session,
			// as on the real switch (SSH sessions included).
			if strings.Contains(line, "management telnet-client ") && msg == "" {
				return
			}
			continue
		}

		switch {
		case line == "exit" || line == "quit":
			return
		case line == "configure terminal" || line == "configure":
			st.mode = modeConfig
		case line == "terminal length 0" && !s.NoTerminalLength:
			st.noPager = true
		case strings.HasPrefix(line, "terminal width ") && !s.NoTerminalWidth:
			n, err := strconv.Atoi(strings.TrimPrefix(line, "terminal width "))
			if err != nil || n < 80 || n > 300 {
				out(invalidInput)
				break
			}
			st.width = n
		case line == "show running-config":
			if !out("Building running configuration. Please wait...\n" + s.RunningConfig()) {
				return
			}
		case line == "show public-key user":
			out(s.loginKeys())
		case line == "dir":
			out("Unit 1:\nFile Name                       Type    Status       Size     Modified\n" +
				"--------------------------------------------------------------------------------\n" +
				"S3900-24T4s-MR-V0177.bin        Image  Active      21109140 2021-03-29 08:39:02\n" +
				"Factory_Default_Config.cfg      Config InActive         317 2021-03-29 08:35:53\n" +
				"fs_s3900_startup1.cfg           Config Active          5237 2024-07-22 03:58:56\n" +
				"-------------------------------------------------------------------------------\n" +
				"                                                        Flash size:      64 MB")
		case line == "show version":
			out(" Unit 1\n Serial Number          : FAKE0000000\n Loader Version         : 0.0.0.0\n Operation Code Version : 0.0.0.0-fake")
		case line == "copy running-config startup-config":
			// No default is offered; an empty answer is refused.
			_, _ = ch.Write([]byte("Startup configuration file name: "))
			name, err := readLine(ch, true)
			if err != nil {
				return
			}
			if strings.TrimSpace(name) == "" {
				out("Invalid file name.")
				break
			}
			s.mu.Lock()
			s.savedTo = strings.TrimSpace(name)
			s.mu.Unlock()
			// Spinner, as the real CLI draws one while flashing.
			_, _ = ch.Write([]byte("\\\b|\b/\b-\b"))
			s.mu.Lock()
			s.saves++
			s.mu.Unlock()
			out("Flash programming started.\nFlash programming completed.\nSuccess.")
		default:
			out(invalidInput)
		}
	}
}
