package fakeswitch

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// MLD snooping, voice VLAN, ARP inspection, IP source guard and per-port
// QoS, as observed on the real switch on 2026-12-17.

// replaceKey drops the lines equal to key or starting with key+" " from
// the list and appends line unless it is empty.
func replaceKey(lines []string, key, line string) []string {
	kept := lines[:0]
	for _, l := range lines {
		if l != key && !strings.HasPrefix(l, key+" ") {
			kept = append(kept, l)
		}
	}
	if line != "" {
		kept = append(kept, line)
	}
	return kept
}

func has(lines []string, line string) bool {
	for _, l := range lines {
		if l == line {
			return true
		}
	}
	return false
}

// globalIndent reports whether the real switch prints this global line
// with a leading space: most MLD snooping lines, for no visible reason.
func globalIndent(l string) bool {
	return strings.HasPrefix(l, "qos map phb-queue ") ||
		strings.HasPrefix(l, "ipv6 mld snooping") && !strings.Contains(l, " mrouter ") && !strings.HasSuffix(l, " fast-leave")
}

// QoS mapping tables, as observed on the real switch on 2026-12-17: an
// entry equal to its default is not printed, entries with the same value
// share a line, and `no qos map <table> <keys>` puts entries back.
// Drop precedence 2 is accepted and ignored.
type qosTable struct {
	valueLen, keyLen int
	def              func(key []string) string
}

var qosTables = map[string]qosTable{
	"cos-dscp": {2, 2, func(k []string) string { return k[0] + " 0" }},
	"dscp-mutation": {2, 1, func(k []string) string {
		d, _ := strconv.Atoi(k[0])
		return strconv.Itoa(d/8) + " " + []string{"0", "1", "0", "3", "0", "1", "0", "3"}[d%8]
	}},
	"dscp-cos":                {2, 2, func(k []string) string { return k[0] + " 0" }},
	"default-drop-precedence": {1, 1, func([]string) string { return "0" }},
	"phb-queue": {1, 1, func(k []string) string {
		p, _ := strconv.Atoi(k[0])
		return []string{"2", "0", "1", "3", "4", "5", "6", "7"}[p%8]
	}},
}

var qosNumsRE = regexp.MustCompile(`^\d+( \d+)*$`)

// qosMap applies `[no] qos map <table> ...` to a list of config lines and
// returns the new list; ok is false if the command is not well formed.
func qosMap(lines []string, body string, no bool) ([]string, bool) {
	f := strings.Fields(body)
	if len(f) < 4 {
		return lines, false
	}
	t, known := qosTables[f[2]]
	prefix := "qos map " + f[2] + " "
	if !known {
		return lines, false
	}
	// Current entries, from the lines already there.
	entries := map[string]string{}
	var rest []string
	for _, l := range lines {
		if !strings.HasPrefix(l, prefix) {
			rest = append(rest, l)
			continue
		}
		lf := strings.Fields(l)[3:]
		for i := t.valueLen + 1; i+t.keyLen <= len(lf); i += t.keyLen {
			entries[strings.Join(lf[i:i+t.keyLen], " ")] = strings.Join(lf[:t.valueLen], " ")
		}
	}
	args := f[3:]
	value := ""
	if !no {
		if len(args) < t.valueLen+1+t.keyLen || args[t.valueLen] != "from" {
			return lines, false
		}
		value, args = strings.Join(args[:t.valueLen], " "), args[t.valueLen+1:]
	}
	if len(args) == 0 || len(args)%t.keyLen != 0 || !qosNumsRE.MatchString(strings.Join(args, " ")) {
		return lines, false
	}
	for i := 0; i < len(args); i += t.keyLen {
		key := args[i : i+t.keyLen]
		k := strings.Join(key, " ")
		delete(entries, k)
		ignored := f[2] == "dscp-cos" && key[1] == "2" ||
			f[2] != "phb-queue" && f[2] != "dscp-cos" && strings.HasSuffix(" "+value, " 2")
		if !no && value != t.def(key) && !ignored {
			entries[k] = value
		}
	}
	// Print: one line per value, keys in order.
	byValue := map[string][]string{}
	for k, v := range entries {
		byValue[v] = append(byValue[v], k)
	}
	values := make([]string, 0, len(byValue))
	for v := range byValue {
		values = append(values, v)
	}
	sort.Strings(values)
	for _, v := range values {
		keys := byValue[v]
		sort.Slice(keys, func(i, j int) bool {
			a, b := strings.Fields(keys[i]), strings.Fields(keys[j])
			for n := range a {
				if a[n] != b[n] {
					x, _ := strconv.Atoi(a[n])
					y, _ := strconv.Atoi(b[n])
					return x < y
				}
			}
			return false
		})
		rest = append(rest, prefix+v+" from "+strings.Join(keys, " "))
	}
	return rest, true
}

var (
	qosIPPortRE = regexp.MustCompile(`^qos map ip-port-dscp (tcp|udp) (\d+)( to [0-7] [0-3])?$`)
	qosIPPrecRE = regexp.MustCompile(`^qos map ip-prec-dscp( [0-7] [0-3]){8}$`)
)

// portQoSMap handles the per-port mapping tables.
func (st *shell) portQoSMap(body string, no bool) (string, bool) {
	p := st.port
	switch {
	case strings.HasPrefix(body, "qos map phb-queue"), strings.HasPrefix(body, "qos map trust-mode"), !strings.HasPrefix(body, "qos map "):
		return "", false
	case body == "qos map ip-prec-dscp" && no:
		p.extra = replaceKey(p.extra, "qos map ip-prec-dscp", "")
		return "", true
	case qosIPPrecRE.MatchString(body) && !no:
		p.extra = replaceKey(p.extra, "qos map ip-prec-dscp", "")
		if body != "qos map ip-prec-dscp 0 0 1 0 2 0 3 0 4 0 5 0 6 0 7 0" {
			p.extra = append(p.extra, body)
		}
		return "", true
	}
	if m := qosIPPortRE.FindStringSubmatch(body); m != nil && no == (m[3] == "") {
		p.extra = replaceKey(p.extra, "qos map ip-port-dscp "+m[1]+" "+m[2], "")
		if !no {
			p.extra = append(p.extra, body)
		}
		return "", true
	}
	lines, ok := qosMap(p.extra, body, no)
	if !ok {
		return invalidInput, true
	}
	p.extra = lines
	return "", true
}

var (
	mldValues = map[string]string{"version": "2", "query-interval": "125", "query-max-response-time": "10",
		"robustness-variable": "2", "mrouter-aging-interval": "300", "unknown-multicast mode": "to-router-port"}
	// Accepted and never printed.
	mldSilent     = map[string]bool{"proxy-reporting": true, "unsolicited-report-interval": true}
	mldVLANListRE = regexp.MustCompile(`^(mrouter interface (ethernet \d+/\d+|port-channel \d+)|static-group [0-9a-f:]+ interface (ethernet \d+/\d+|port-channel \d+))$`)
)

// mld handles `[no] ipv6 mld snooping <rest>`; the bare switch is handled
// with the other plain ones.
func (s *Switch) mld(body string, no bool) string {
	const base = "ipv6 mld snooping "
	rest := strings.TrimPrefix(body, base)
	f := strings.Fields(rest)
	if f[0] == "vlan" {
		if len(f) < 3 {
			return "% Incomplete command."
		}
		line := base + rest
		opt := strings.Join(f[2:], " ")
		if opt != "fast-leave" && !mldVLANListRE.MatchString(opt) {
			return invalidInput
		}
		s.globals = without(s.globals, line)
		if !no {
			s.globals = append(s.globals, line)
		}
		return ""
	}
	if mldSilent[f[0]] {
		return ""
	}
	if rest == "querier" {
		s.globals = without(s.globals, body)
		if !no {
			s.globals = append(s.globals, body)
		}
		return ""
	}
	name, args := f[0], f[1:]
	if name == "unknown-multicast" && len(f) >= 2 && f[1] == "mode" {
		name, args = "unknown-multicast mode", f[2:]
	}
	def, ok := mldValues[name]
	switch {
	case !ok:
		return invalidInput
	case no && len(args) == 0:
		s.globals = replaceKey(s.globals, base+name, "")
	case !no && len(args) == 1 && args[0] == def:
		s.globals = replaceKey(s.globals, base+name, "")
	case !no && len(args) == 1:
		s.globals = replaceKey(s.globals, base+name, base+name+" "+args[0])
	default:
		return "% Incomplete command."
	}
	return ""
}

var voiceOUIRE = regexp.MustCompile(`(?i)^(no )?voice vlan mac-address ([0-9a-f]{2}(?:-[0-9a-f]{2}){5})(?: ([0-9a-f]{2}(?:-[0-9a-f]{2}){5})(?: description (\S+))?)?$`)

// voice handles the global `voice vlan ...` lines; ok is false for others.
func (s *Switch) voice(line string) (string, bool) {
	body, no := strings.CutPrefix(line, "no ")
	if body != "voice vlan" && !strings.HasPrefix(body, "voice vlan ") {
		return "", false
	}
	f := strings.Fields(body)
	drop := func(match func(string) bool) {
		kept := s.globals[:0]
		for _, l := range s.globals {
			if !match(l) {
				kept = append(kept, l)
			}
		}
		s.globals = kept
	}
	isID := func(l string) bool {
		g := strings.Fields(l)
		_, err := strconv.Atoi(g[len(g)-1])
		return len(g) == 3 && g[0] == "voice" && g[1] == "vlan" && err == nil
	}
	switch {
	case no && len(f) == 2:
		drop(isID)
	case !no && len(f) == 3 && isID(body):
		drop(isID)
		s.globals = append(s.globals, body)
	case len(f) >= 3 && f[2] == "aging":
		s.globals = replaceKey(s.globals, "voice vlan aging", "")
		switch {
		case no && len(f) == 3:
		case !no && len(f) == 4:
			if f[3] != "1440" {
				s.globals = append(s.globals, body)
			}
		default:
			return "% Incomplete command.", true
		}
	case len(f) >= 3 && f[2] == "mac-address":
		m := voiceOUIRE.FindStringSubmatch(line)
		if m == nil {
			return invalidInput, true
		}
		if m[3] == "" {
			return "% Incomplete command.", true
		}
		// Printed in upper case, the description in quotes.
		key := "voice vlan mac-address " + strings.ToUpper(m[2]) + " " + strings.ToUpper(m[3])
		s.globals = replaceKey(s.globals, key, "")
		if !no {
			if m[4] != "" {
				key += ` description "` + m[4] + `"`
			}
			s.globals = append(s.globals, key)
		}
	default:
		return invalidInput, true
	}
	return "", true
}

var (
	arpVLANRE     = regexp.MustCompile(`^(no )?ip arp inspection vlan (\d+)$`)
	arpValidateRE = regexp.MustCompile(`^ip arp inspection validate((?: (?:dst-mac|ip|src-mac))+)$`)
	arpLogRE      = regexp.MustCompile(`^ip arp inspection log-buffer logs \d+ interval \d+$`)
	bindingRE     = regexp.MustCompile(`^ip source binding (?:mode (acl|mac) )?mac (\S+) vlan (\d+) ip (\S+) interface ethernet (\S+)$`)
	arpFilterRE   = regexp.MustCompile(`^(no )?ip arp inspection filter (\S+) vlan (\d+)( static)?$`)
	v6BindingRE   = regexp.MustCompile(`^ipv6 source binding mac (\S+) vlan (\d+) ipv6 (\S+) interface ethernet (\S+)$`)
	noV6BindingRE = regexp.MustCompile(`^no ipv6 source binding (\S+) (\S+)$`)
	noBindingRE   = regexp.MustCompile(`^no ip source binding mode (acl|mac) (\S+) (\S+)$`)
)

// arp handles the global ARP inspection and source binding lines, other
// than the bare `ip arp inspection` switch.
func (s *Switch) arp(line string) (string, bool) {
	if m := arpVLANRE.FindStringSubmatch(line); m != nil {
		// Printed as one line with a merged list, ranges included.
		set := map[int]bool{}
		for _, l := range s.globals {
			if v, ok := strings.CutPrefix(l, "ip arp inspection vlan "); ok {
				ids, _ := parseList(v)
				for _, id := range ids {
					set[id] = true
				}
			}
		}
		s.globals = replaceKey(s.globals, "ip arp inspection vlan", "")
		n, _ := strconv.Atoi(m[2])
		set[n] = m[1] == ""
		var ids []int
		for id := 1; id <= 4094; id++ {
			if set[id] {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			s.globals = append(s.globals, "ip arp inspection vlan "+formatList(ids))
		}
		return "", true
	}
	if m := arpValidateRE.FindStringSubmatch(line); m != nil {
		// Additive, one line per check; only removable all together.
		for _, w := range strings.Fields(m[1]) {
			if l := "ip arp inspection validate " + w; !has(s.globals, l) {
				s.globals = append(s.globals, l)
			}
		}
		return "", true
	}
	if m := arpFilterRE.FindStringSubmatch(line); m != nil {
		key := "ip arp inspection filter " + m[2] + " vlan " + m[3]
		s.globals = replaceKey(s.globals, key, "")
		id, _ := strconv.Atoi(m[3])
		_, exists := s.vlans[id]
		switch {
		case m[1] != "" && m[4] != "":
			return invalidInput, true // assumed; only the form without `static` was seen
		case m[1] == "" && exists: // a VLAN that does not exist is silently ignored
			s.globals = append(s.globals, key+m[4])
		}
		return "", true
	}
	if m := v6BindingRE.FindStringSubmatch(line); m != nil {
		addr := strings.ToLower(m[3])
		kept := s.globals[:0]
		for _, l := range s.globals {
			if !(strings.HasPrefix(l, "ipv6 source binding mac "+m[1]+" vlan ") && strings.Contains(l, " ipv6 "+addr+" ")) {
				kept = append(kept, l)
			}
		}
		s.globals = append(kept, "ipv6 source binding mac "+m[1]+" vlan "+m[2]+" ipv6 "+addr+" interface ethernet "+m[4])
		return "", true
	}
	if m := noV6BindingRE.FindStringSubmatch(line); m != nil {
		kept := s.globals[:0]
		for _, l := range s.globals {
			if !(strings.HasPrefix(l, "ipv6 source binding mac "+m[1]+" vlan ") && strings.Contains(l, " ipv6 "+strings.ToLower(m[2])+" ")) {
				kept = append(kept, l)
			}
		}
		s.globals = kept
		return "", true
	}
	switch {
	case line == "ip arp inspection log-buffer logs 20 interval 10":
		// The defaults; nothing is printed.
		s.globals = replaceKey(s.globals, "ip arp inspection log-buffer", "")
		return "", true
	case line == "no ip arp inspection validate":
		s.globals = replaceKey(s.globals, "ip arp inspection validate", "")
		return "", true
	case arpLogRE.MatchString(line):
		s.globals = replaceKey(s.globals, "ip arp inspection log-buffer", line)
		return "", true
	case line == "no ip arp inspection log-buffer logs":
		s.globals = replaceKey(s.globals, "ip arp inspection log-buffer", "")
		return "", true
	}
	if m := bindingRE.FindStringSubmatch(line); m != nil {
		table := m[1]
		if table == "" {
			table = "acl"
		}
		key := "ip source binding mode " + table + " mac " + m[2]
		kept := s.globals[:0]
		for _, l := range s.globals {
			if !(strings.HasPrefix(l, key+" vlan ") && strings.Contains(l, " ip "+m[4]+" ")) {
				kept = append(kept, l)
			}
		}
		s.globals = append(kept, key+" vlan "+m[3]+" ip "+m[4]+" interface ethernet "+m[5])
		return "", true
	}
	if m := noBindingRE.FindStringSubmatch(line); m != nil {
		key := "ip source binding mode " + m[1] + " mac " + m[2]
		kept := s.globals[:0]
		for _, l := range s.globals {
			if !(strings.HasPrefix(l, key+" vlan ") && strings.Contains(l, " ip "+m[3]+" ")) {
				kept = append(kept, l)
			}
		}
		s.globals = kept
		return "", true
	}
	return "", false
}

var (
	queueWeightRE = regexp.MustCompile(`^queue weight( (?:[1-9]|1[0-5])){8}$`)
	queueModeRE   = regexp.MustCompile(`^queue mode (wrr|strict|strict-wrr( [01]){8})$`)
)

// hidden reports whether a stored port line is not printed right now: the
// voice VLAN rules without a mode, the queue weights in strict mode.
func hidden(p *port, l string) bool {
	switch {
	case l == "voice vlan rule lldp", l == "no voice vlan rule oui":
		return !has(p.extra, "voice vlan auto") && !has(p.extra, "voice vlan manual")
	case strings.HasPrefix(l, "queue weight "):
		return has(p.extra, "queue mode strict")
	}
	return false
}

// portExtra handles the per-port QoS, voice VLAN, ARP inspection and
// source guard lines; ok is false for anything else.
func (st *shell) portExtra(line string) (string, bool) {
	p := st.port
	body, no := strings.CutPrefix(line, "no ")
	f := strings.Fields(body)
	// value sets `<key> <v>`, printing nothing for the default; the `no`
	// form takes the key alone.
	value := func(key, def string) (string, bool) {
		rest := strings.TrimPrefix(strings.TrimPrefix(body, key), " ")
		switch {
		case no && rest == "":
			p.extra = replaceKey(p.extra, key, "")
		case !no && rest != "" && !strings.Contains(rest, " "):
			p.extra = replaceKey(p.extra, key, "")
			if rest != def {
				p.extra = append(p.extra, body)
			}
		default:
			return invalidInput, true
		}
		return "", true
	}
	flag := func() (string, bool) {
		p.extra = without(p.extra, body)
		if !no {
			p.extra = append(p.extra, body)
		}
		return "", true
	}
	if out, ok := st.portQoSMap(body, no); ok {
		return out, true
	}
	switch {
	case strings.HasPrefix(body, "qos map trust-mode"):
		if !no && len(f) == 4 && f[3] != "cos" && f[3] != "dscp" && f[3] != "ip-precedence" {
			return invalidInput, true
		}
		return value("qos map trust-mode", "cos")
	case strings.HasPrefix(body, "switchport priority default"):
		return value("switchport priority default", "0")
	case body == "queue mode" && no, queueModeRE.MatchString(body) && !no:
		p.extra = replaceKey(p.extra, "queue mode", "")
		if !no && body != "queue mode wrr" {
			p.extra = append(p.extra, body)
		}
		return "", true
	case body == "queue weight" && no:
		if has(p.extra, "queue mode strict") {
			return "Failed to set default queue weights on ethernet 1/" + strconv.Itoa(st.portNum), true
		}
		p.extra = replaceKey(p.extra, "queue weight", "")
		return "", true
	case queueWeightRE.MatchString(body) && !no:
		p.extra = replaceKey(p.extra, "queue weight", "")
		if body != "queue weight 1 2 4 6 8 10 12 14" {
			p.extra = append(p.extra, body)
		}
		return "", true
	case body == "voice vlan" && no, (body == "voice vlan auto" || body == "voice vlan manual") && !no:
		p.extra = without(without(p.extra, "voice vlan auto"), "voice vlan manual")
		if !no {
			p.extra = append(p.extra, body)
		}
		return "", true
	case body == "voice vlan rule oui", body == "voice vlan rule lldp":
		// OUI is on unless `no voice vlan rule oui` is stored, LLDP is on
		// when its line is; one of them must stay on.
		oui, lldp := !has(p.extra, "no voice vlan rule oui"), has(p.extra, "voice vlan rule lldp")
		if f[3] == "oui" {
			oui = !no
		} else {
			lldp = !no
		}
		if !oui && !lldp {
			return "Fail to set voice vlan rule.", true
		}
		p.extra = without(without(p.extra, "no voice vlan rule oui"), "voice vlan rule lldp")
		if lldp {
			p.extra = append(p.extra, "voice vlan rule lldp")
		}
		if !oui {
			p.extra = append(p.extra, "no voice vlan rule oui")
		}
		return "", true
	case body == "voice vlan security":
		return flag()
	case strings.HasPrefix(body, "voice vlan set cos"):
		return value("voice vlan set cos", "6")
	case body == "ip arp inspection trust":
		return flag()
	case body == "ip arp inspection limit" && no:
		p.extra = replaceKey(p.extra, "ip arp inspection limit", "")
		return "", true
	case !no && (body == "ip arp inspection limit none" || len(f) == 6 && strings.HasPrefix(body, "ip arp inspection limit rate ")):
		p.extra = replaceKey(p.extra, "ip arp inspection limit", "")
		if body != "ip arp inspection limit rate 15" {
			p.extra = append(p.extra, body)
		}
		return "", true
	case body == "ip source mode" && no, body == "ip source mode mac" && !no:
		p.extra = without(p.extra, "ip source mode acl")
		return "", true
	case body == "ip source mode acl" && !no:
		p.extra = append(without(p.extra, body), body)
		return "", true
	case body == "ip source max-binding" && no:
		p.extra = replaceKey(p.extra, "ip source mode acl max-binding", "")
		return "", true
	case !no && len(f) == 4 && strings.HasPrefix(body, "ip source max-binding "),
		!no && len(f) == 6 && (strings.HasPrefix(body, "ip source mode acl max-binding ") || strings.HasPrefix(body, "ip source mode mac max-binding ")):
		// The short form is the ACL table's limit. 16 is the default.
		table, n := "acl", f[len(f)-1]
		if len(f) == 6 {
			table = f[3]
		}
		key := "ip source mode " + table + " max-binding"
		p.extra = replaceKey(p.extra, key, "")
		if n != "16" {
			p.extra = append(p.extra, key+" "+n)
		}
		return "", true
	case body == "ipv6 source" && no, body == "ipv6 source sip" && !no:
		p.extra = without(p.extra, "ipv6 source sip")
		if !no {
			p.extra = append(p.extra, body)
		}
		return "", true
	case strings.HasPrefix(body, "ipv6 source max-binding"):
		return value("ipv6 source max-binding", "5")
	case body == "ip source" && no, (body == "ip source sip" || body == "ip source sip-mac") && !no:
		p.extra = without(without(p.extra, "ip source sip"), "ip source sip-mac")
		if !no {
			p.extra = append(p.extra, body)
		}
		return "", true
	}
	return "", false
}

// DoS protection, CPU guard, utilization alarms and RMON, as observed on
// the real switch on 2026-12-17. The built-in RMON entries (alarm N, stats
// N, history 2N-1 and 2N for port N) are not imitated; the provider keeps
// clear of their indexes.

var (
	dosRE = regexp.MustCompile(`^(no )?(dos-protection (?:land|tcp-null-scan|tcp-syn-fin-scan|tcp-xmas-scan)|cpu guard|cpu guard trap)$`)
	// Threshold pairs: the upper one must stay above the lower one.
	thresholdRE = regexp.MustCompile(`^(no )?(cpu guard (?:high|low)-watermark|cpu guard (?:max|min)-threshold|(?:cpu|memory) (?:rising|falling))(?: (\d+))?$`)
	thresholds  = map[string]struct {
		def   int
		other string
		upper bool
		fail  string
	}{
		"cpu guard high-watermark": {90, "cpu guard low-watermark", true, "Failed to set CPU guard high watermark."},
		"cpu guard low-watermark":  {70, "cpu guard high-watermark", false, "Failed to set CPU guard low watermark."},
		"cpu guard max-threshold":  {500, "cpu guard min-threshold", true, "Failed to set CPU guard maximum threshold."},
		"cpu guard min-threshold":  {50, "cpu guard max-threshold", false, "Failed to set CPU guard minimum threshold."},
		"cpu rising":               {90, "cpu falling", true, "Failed to set rising threshold of CPU utilization alarm."},
		"cpu falling":              {70, "cpu rising", false, "Failed to set falling threshold of CPU utilization alarm."},
		"memory rising":            {90, "memory falling", true, "Failed to set rising threshold of memory utilization alarm."},
		"memory falling":           {70, "memory rising", false, "Failed to set falling threshold of memory utilization alarm."},
	}
	rmonGlobalRE = regexp.MustCompile(`^(no )?(rmon (?:event|alarm) \d+)( .+)?$`)
	rmonPortRE   = regexp.MustCompile(`^(no )?rmon collection (history|stats) (\d+)( .+)?$`)
)

// guard handles the global DoS protection, CPU guard, alarm threshold and
// RMON lines; ok is false for anything else.
func (s *Switch) guard(line string) (string, bool) {
	if body, no := strings.CutPrefix(line, "no "); strings.HasPrefix(body, "qos map phb-queue ") {
		lines, ok := qosMap(s.globals, body, no)
		if !ok {
			return invalidInput, true
		}
		s.globals = lines
		return "", true
	}
	if m := dosRE.FindStringSubmatch(line); m != nil {
		s.globals = without(s.globals, m[2])
		if m[1] == "" {
			s.globals = append(s.globals, m[2])
		}
		return "", true
	}
	if m := thresholdRE.FindStringSubmatch(line); m != nil {
		t := thresholds[m[2]]
		value := func(key string) int {
			n := thresholds[key].def
			for _, l := range s.globals {
				if v, ok := strings.CutPrefix(l, key+" "); ok {
					n, _ = strconv.Atoi(v)
				}
			}
			return n
		}
		n := t.def
		switch {
		case m[1] != "" && m[3] == "":
		case m[1] == "" && m[3] != "":
			n, _ = strconv.Atoi(m[3])
		default:
			return "% Incomplete command.", true
		}
		// Whether equal values are refused was not tried; assumed so.
		if other := value(t.other); t.upper && n <= other || !t.upper && n >= other {
			return t.fail, true
		}
		s.globals = replaceKey(s.globals, m[2], "")
		if n != t.def {
			s.globals = append(s.globals, m[2]+" "+strconv.Itoa(n))
		}
		return "", true
	}
	if m := rmonGlobalRE.FindStringSubmatch(line); m != nil {
		exists := false
		for _, l := range s.globals {
			exists = exists || l == m[2] || strings.HasPrefix(l, m[2]+" ")
		}
		if m[1] != "" {
			if m[3] != "" {
				return invalidInput, true
			}
			if !exists {
				return "Failed to delete the entry.", true
			}
			s.globals = replaceKey(s.globals, m[2], "")
			return "", true
		}
		s.globals = replaceKey(s.globals, m[2], m[2]+m[3])
		return "", true
	}
	return "", false
}

// rmonPort handles `[no] rmon collection history|stats N ...` on a port.
// The real switch prints two spaces before the index, and a history entry
// always with its buckets and interval.
func (st *shell) rmonPort(line string) (string, bool) {
	m := rmonPortRE.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	p := st.port
	key := "rmon collection " + m[2] + "  " + m[3]
	p.extra = replaceKey(p.extra, key, "")
	if m[1] != "" {
		return "", true
	}
	opts := map[string]string{}
	f := strings.Fields(m[4])
	for i := 0; i+1 < len(f); i += 2 {
		opts[f[i]] = f[i+1]
	}
	if len(f)%2 != 0 {
		return invalidInput, true
	}
	out := key
	if opts["owner"] != "" {
		out += " owner " + opts["owner"]
	}
	if m[2] == "history" {
		b, i := opts["buckets"], opts["interval"]
		if b == "" {
			b = "50"
		}
		if i == "" {
			i = "1800"
		}
		out += " buckets " + b + " interval " + i
	}
	p.extra = append(p.extra, out)
	return "", true
}
