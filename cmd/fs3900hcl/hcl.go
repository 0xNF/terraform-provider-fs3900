package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/0xNF/terraform-provider-fs3900/internal/provider"
	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var notIdent = regexp.MustCompile(`[^a-z0-9_]+`)

// generateHCL describes every VLAN and Ethernet port as it is configured
// now, each with an import block, so that `tofu plan` right afterwards
// reports imports and no changes. Only settings that differ from the switch
// defaults are written, plus the port mode.
func generateHCL(rc *cli.RunningConfig) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	list := func(ids []int) string {
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = fmt.Sprint(id)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}

	for _, id64 := range rc.VLANIDs() {
		id := int(id64)
		label := fmt.Sprintf("vlan_%d", id)
		w("import {\n  to = fs3900_vlan.%s\n  id = \"%d\"\n}", label, id)
		w("resource \"fs3900_vlan\" %q {", label)
		w("  vlan_id = %d", id)
		if name := rc.VLANs[id].Name; name != "" {
			w("  name    = %q", name)
		}
		w("}\n")
	}

	// Switch-wide singletons: only what the switch has set is written, so
	// the plan after import is empty.
	global := func(prefix string) []string {
		var out []string
		for _, l := range rc.LinesIn("") {
			if v, ok := strings.CutPrefix(l, prefix+" "); ok {
				out = append(out, v)
			}
		}
		return out
	}
	flag := func(line string) bool {
		for _, l := range rc.LinesIn("") {
			if l == line {
				return true
			}
		}
		return false
	}
	quoted := func(vals []string) string {
		q := make([]string, len(vals))
		for i, v := range vals {
			q[i] = fmt.Sprintf("%q", v)
		}
		return "[" + strings.Join(q, ", ") + "]"
	}
	first := func(vals []string) string {
		if len(vals) == 0 {
			return ""
		}
		v := vals[0] // multi-word values are printed in double quotes
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		return v
	}
	singleton := func(typ string, body func()) {
		w("import {\n  to = fs3900_%s.this\n  id = %q\n}", typ, typ)
		w("resource \"fs3900_%s\" \"this\" {", typ)
		body()
		w("}\n")
	}
	singleton("system", func() {
		w("  hostname = %q", first(global("hostname")))
		w("  location = %q", first(global("snmp-server system-location")))
		w("  contact = %q", first(global("snmp-server system-contact")))
		w("  lldp_system_name = %q", first(global("lldp system-name")))
		w("  jumbo_frame = %t", flag("jumbo frame"))
	})
	singleton("time", func() {
		w("  ntp_enabled = %t", flag("ntp client"))
		w("  ntp_servers = %s", quoted(global("ntp server")))
		w("  sntp_servers = %s", quoted(global("sntp server")))
		w("  timezone = %q", first(global("clock timezone-predefined")))
	})
	singleton("dns", func() {
		w("  lookup = %t", flag("dns domain-lookup"))
		w("  servers = %s", quoted(global("dns server")))
		w("  domain = %q", first(global("dns domain")))
	})

	singleton("logging", func() {
		servers := global("logging server address")
		for i := range servers {
			servers[i] = strings.TrimSuffix(servers[i], " port 514")
		}
		w("  enabled = %t", !flag("no logging on"))
		w("  servers = %s", quoted(servers))
	})
	singleton("services", func() {
		w("  ssh = %t", flag("ip ssh server enable"))
		w("  telnet = %t", !flag("no service telnet enable"))
		w("  http = %t", !flag("no service http enable"))
		w("  https = %t", !flag("no service https enable"))
		w("  snmp = %t", !flag("no snmp-server enable"))
	})
	singleton("spanning_tree", func() {
		num := func(prefix string, def int) int {
			if v := first(global(prefix)); v != "" {
				if n, err := strconv.Atoi(v); err == nil {
					return n
				}
			}
			return def
		}
		mode := first(global("spanning-tree mode"))
		if mode == "" {
			mode = "rstp"
		}
		w("  enabled = %t", !flag("no spanning-tree enable"))
		w("  mode = %q", mode)
		w("  priority = %d", num("spanning-tree priority", 32768))
		w("  hello_time = %d", num("spanning-tree hello-time", 2))
		w("  max_age = %d", num("spanning-tree max-age", 20))
		w("  forward_time = %d", num("spanning-tree forward-time", 15))
	})
	for _, key := range rc.InterfaceNames() {
		id, ok := strings.CutPrefix(key, "vlan ")
		ifc := rc.Interfaces[key]
		if !ok {
			continue
		}
		if s := provider.ParseIPv6Settings(rc.LinesIn("interface " + key)); s.Enabled || s.SuppressRA || len(s.Addresses) > 0 {
			w("import {\n  to = fs3900_vlan_interface_ipv6.vlan_%s\n  id = %q\n}", id, id)
			w("resource \"fs3900_vlan_interface_ipv6\" \"vlan_%s\" {", id)
			w("  vlan_id = %s", id)
			if s.Enabled {
				w("  enabled = true")
			}
			if s.SuppressRA {
				w("  router_advertisements = false")
			}
			addrs := []string{}
			for _, a := range s.Addresses {
				if strings.Contains(a, " ") {
					w("  # not supported, would be removed: %s", a)
				} else {
					addrs = append(addrs, strconv.Quote(a))
				}
			}
			w("  addresses = [%s]", strings.Join(addrs, ", "))
			w("}\n")
		}
		if ifc.IPAddress == "" {
			continue
		}
		w("import {\n  to = fs3900_vlan_interface.vlan_%s\n  id = %q\n}", id, id)
		w("resource \"fs3900_vlan_interface\" \"vlan_%s\" {", id)
		w("  vlan_id = %s", id)
		w("  ip_address = %q", ifc.IPAddress)
		w("  netmask = %q", ifc.Netmask)
		w("}\n")
	}
	for i, v := range global("ip route") {
		f := strings.Fields(v)
		if len(f) != 3 {
			continue
		}
		w("import {\n  to = fs3900_static_route.route_%d\n  id = %q\n}", i+1, strings.Join(f, "/"))
		w("resource \"fs3900_static_route\" \"route_%d\" {", i+1)
		w("  destination = %q", f[0])
		w("  netmask = %q", f[1])
		w("  gateway = %q", f[2])
		w("}\n")
	}
	for _, v := range global("management ip address") {
		if f := strings.Fields(v); len(f) == 2 {
			w("import {\n  to = fs3900_management_address.oob\n  id = \"management_address\"\n}")
			w("resource \"fs3900_management_address\" \"oob\" {")
			w("  address = %q", f[0])
			w("  netmask = %q", f[1])
			w("}\n")
		}
	}
	for _, svc := range []string{"http", "snmp", "telnet"} {
		for i, v := range global("management " + svc + "-client") {
			f := strings.Fields(v)
			if len(f) != 2 {
				continue
			}
			w("import {\n  to = fs3900_management_filter.%s_%d\n  id = %q\n}", svc, i+1, svc+"/"+f[0])
			w("resource \"fs3900_management_filter\" \"%s_%d\" {", svc, i+1)
			w("  service = %q", svc)
			w("  start = %q", f[0])
			w("  end = %q", f[1])
			w("}\n")
		}
	}
	users := map[string]bool{}
	for _, v := range global("username") {
		users[strings.Fields(v)[0]] = true
	}
	if len(users) > 0 {
		w("# %d login accounts exist on the switch. Their password hashes are", len(users))
		w("# secrets, so they are not written here; declare them with fs3900_user")
		w("# (import id: the user name).\n")
	}
	for _, l := range rc.LinesIn("") {
		kind, name := "standard", ""
		if rest, ok := strings.CutPrefix(l, "IP access-list "); ok {
			name = rest
			if n, ext := strings.CutPrefix(rest, "extended "); ext {
				kind, name = "extended", n
			}
		} else if rest, ok := strings.CutPrefix(l, "MAC access-list "); ok {
			kind, name = "mac", rest
		} else if rest, ok := strings.CutPrefix(l, "arp access-list "); ok {
			kind, name = "arp", rest
		} else {
			continue
		}
		label := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
				return r
			}
			return '_'
		}, name)
		if kind == "mac" || kind == "arp" {
			label = kind + "_" + label
		}
		w("import {\n  to = fs3900_acl.acl_%s\n  id = %q\n}", label, kind+"/"+name)
		w("resource \"fs3900_acl\" \"acl_%s\" {", label)
		w("  name = %q", name)
		w("  type = %q", kind)
		w("  rules = %s", quoted(rc.LinesIn(l)))
		w("}\n")
	}
	singleton("loopback_detection", func() {
		w("  enabled = %t", flag("loopback-detect enable"))
	})
	// num prints the number on a `<prefix> <n>` line, or def without one.
	num := func(prefix, def string) string {
		for _, v := range global(prefix) {
			if !strings.Contains(v, " ") {
				return v
			}
		}
		return def
	}
	singleton("igmp_snooping", func() {
		w("  enabled = %t", flag("ip igmp snooping"))
		w("  version = %s", num("ip igmp snooping version", "2"))
		vlans := []string{}
		for _, v := range global("ip igmp snooping vlan") {
			if !strings.Contains(v, " ") {
				vlans = append(vlans, v)
			}
		}
		w("  vlans = %s", quoted(vlans))
		w("  querier = %t", !flag("no ip igmp snooping querier"))
		w("  discard_unknown = %t", !flag("no ip igmp snooping discard-unknown"))
		w("  proxy_reporting = %t", flag("ip igmp snooping proxy-reporting"))
		w("  router_alert_check = %t", flag("ip igmp snooping router-alert-option-check"))
		w("  tcn_flood = %t", flag("ip igmp snooping tcn-flood"))
		w("  tcn_query_solicit = %t", flag("ip igmp snooping tcn-query-solicit"))
		w("  version_exclusive = %t", flag("ip igmp snooping version-exclusive"))
		w("  mrouter_aging_interval = %s", num("ip igmp snooping mrouter-aging-interval", "300"))
		w("  unsolicited_report_interval = %s", num("ip igmp snooping unsolicited-report-interval", "400"))
	})
	// Per-VLAN IGMP options: one resource for each VLAN that has any.
	igmpVLANs := map[string]bool{}
	for _, v := range global("ip igmp snooping vlan") {
		id, rest, _ := strings.Cut(v, " ")
		if rest == "" || igmpVLANs[id] {
			continue
		}
		igmpVLANs[id] = true
		p := "ip igmp snooping vlan " + id + " "
		w("import {\n  to = fs3900_igmp_snooping_vlan.vlan_%s\n  id = %q\n}", id, id)
		w("resource \"fs3900_igmp_snooping_vlan\" \"vlan_%s\" {", id)
		w("  vlan_id = %s", id)
		w("  fast_leave = %t", flag(p+"fast-leave"))
		w("  version = %s", num(p+"version", "0"))
		w("  version_exclusive = %t", flag(p+"version-exclusive"))
		w("  query_interval = %s", num(p+"query-interval", "125"))
		w("  query_max_response_time = %s", num(p+"query-max-response-time", "100"))
		w("  last_member_query_interval = %s", num(p+"last-member-query-interval", "10"))
		w("  last_member_query_count = %s", num(p+"last-member-query-count", "2"))
		w("  general_query_suppression = %t", flag(p+"general-query-suppression"))
		w("  mrd = %t", flag(p+"mrd"))
		w("  proxy_address = %q", first(global(p+"proxy-address")))
		w("  proxy_reporting = %q", first(global(p+"proxy-reporting")))
		w("  mrouter_ports = %s", quoted(global(p+"mrouter interface")))
		w("  static_groups = %s", quoted(global(p+"static-group")))
		w("}\n")
	}
	singleton("mld_snooping", func() {
		p := "ipv6 mld snooping "
		w("  enabled = %t", flag("ipv6 mld snooping"))
		w("  version = %s", num(p+"version", "2"))
		w("  querier = %t", flag(p+"querier"))
		w("  query_interval = %s", num(p+"query-interval", "125"))
		w("  query_max_response_time = %s", num(p+"query-max-response-time", "10"))
		w("  robustness = %s", num(p+"robustness-variable", "2"))
		w("  mrouter_aging_interval = %s", num(p+"mrouter-aging-interval", "300"))
		mode := first(global(p + "unknown-multicast mode"))
		if mode == "" {
			mode = "to-router-port"
		}
		w("  unknown_multicast = %q", mode)
	})
	mldVLANs := map[string]bool{}
	for _, v := range global("ipv6 mld snooping vlan") {
		id, rest, _ := strings.Cut(v, " ")
		if rest == "" || mldVLANs[id] {
			continue
		}
		mldVLANs[id] = true
		p := "ipv6 mld snooping vlan " + id + " "
		w("import {\n  to = fs3900_mld_snooping_vlan.vlan_%s\n  id = %q\n}", id, id)
		w("resource \"fs3900_mld_snooping_vlan\" \"vlan_%s\" {", id)
		w("  vlan_id = %s", id)
		w("  fast_leave = %t", flag(p+"fast-leave"))
		w("  mrouter_ports = %s", quoted(global(p+"mrouter interface")))
		w("  static_groups = %s", quoted(global(p+"static-group")))
		w("}\n")
	}
	singleton("voice_vlan", func() {
		id, ouis := "", []string{}
		for _, v := range global("voice vlan") {
			if f := strings.Fields(v); len(f) == 1 {
				id = v
			} else if f[0] == "mac-address" && len(f) >= 3 {
				ouis = append(ouis, f[1]+" "+f[2])
			}
		}
		w("  vlan_id = %q", id)
		w("  aging = %s", num("voice vlan aging", "1440"))
		w("  ouis = %s", quoted(ouis))
	})
	singleton("arp_inspection", func() {
		w("  enabled = %t", flag("ip arp inspection"))
		vlans := []string{}
		for _, v := range global("ip arp inspection vlan") {
			if ids, err := cli.ParseVLANList(v); err == nil {
				for _, id := range ids {
					vlans = append(vlans, fmt.Sprint(id))
				}
			}
		}
		w("  vlans = %s", quoted(vlans))
		checks := []string{}
		for _, v := range global("ip arp inspection validate") {
			checks = append(checks, strings.Fields(v)...)
		}
		w("  validate = %s", quoted(checks))
		w("  filters = %s", quoted(global("ip arp inspection filter")))
		logs, interval := "20", "10"
		for _, v := range global("ip arp inspection log-buffer logs") {
			if f := strings.Fields(v); len(f) == 3 {
				logs, interval = f[0], f[2]
			}
		}
		w("  log_buffer_logs = %s", logs)
		w("  log_buffer_interval = %s", interval)
	})
	for i, v := range global("ipv6 source binding mac") {
		// M vlan V ipv6 A interface ethernet P
		f := strings.Fields(v)
		if len(f) != 8 {
			continue
		}
		w("import {\n  to = fs3900_ipv6_source_binding.binding_%d\n  id = %q\n}", i+1, strings.ToLower(f[0])+"/"+f[4])
		w("resource \"fs3900_ipv6_source_binding\" \"binding_%d\" {", i+1)
		w("  mac = %q", strings.ToLower(f[0]))
		w("  ip_address = %q", f[4])
		w("  vlan_id = %s", f[2])
		w("  port = %q", f[7])
		w("}\n")
	}
	for i, v := range global("ip source binding mode") {
		// T mac M vlan V ip A interface ethernet P
		f := strings.Fields(v)
		if len(f) != 10 {
			continue
		}
		w("import {\n  to = fs3900_ip_source_binding.binding_%d\n  id = %q\n}", i+1, f[0]+"/"+strings.ToLower(f[2])+"/"+f[6])
		w("resource \"fs3900_ip_source_binding\" \"binding_%d\" {", i+1)
		w("  table = %q", f[0])
		w("  mac = %q", strings.ToLower(f[2]))
		w("  ip_address = %q", f[6])
		w("  vlan_id = %s", f[4])
		w("  port = %q", f[9])
		w("}\n")
	}
	singleton("dos_protection", func() {
		w("  land = %t", flag("dos-protection land"))
		w("  tcp_null_scan = %t", flag("dos-protection tcp-null-scan"))
		w("  tcp_syn_fin_scan = %t", flag("dos-protection tcp-syn-fin-scan"))
		w("  tcp_xmas_scan = %t", flag("dos-protection tcp-xmas-scan"))
	})
	singleton("cpu_guard", func() {
		w("  enabled = %t", flag("cpu guard"))
		w("  high_watermark = %s", num("cpu guard high-watermark", "90"))
		w("  low_watermark = %s", num("cpu guard low-watermark", "70"))
		w("  max_threshold = %s", num("cpu guard max-threshold", "500"))
		w("  min_threshold = %s", num("cpu guard min-threshold", "50"))
		w("  trap = %t", flag("cpu guard trap"))
	})
	singleton("utilization_alarm", func() {
		w("  cpu_rising = %s", num("cpu rising", "90"))
		w("  cpu_falling = %s", num("cpu falling", "70"))
		w("  memory_rising = %s", num("memory rising", "90"))
		w("  memory_falling = %s", num("memory falling", "70"))
	})
	singleton("qos_queue_map", func() {
		queues := []string{"2", "0", "1", "3", "4", "5", "6", "7"}
		for _, l := range rc.LinesIn("") {
			if table, entries := cli.ParseQoSMapLine(l); table == "phb-queue" {
				for phb, queue := range entries {
					if p, err := strconv.Atoi(phb); err == nil && p >= 0 && p < 8 {
						queues[p] = queue
					}
				}
			}
		}
		w("  queues = [%s]", strings.Join(queues, ", "))
	})
	// RMON. Events can carry a trap community, a secret: counted only.
	// Entries with a built-in index (see fs3900_rmon_alarm) are skipped.
	if n := len(global("rmon event")); n > 0 {
		w("# %d RMON events exist on the switch. They may hold a trap community,", n)
		w("# so they are not written here; declare them with fs3900_rmon_event")
		w("# (import id: the index).\n")
	}
	for _, v := range global("rmon alarm") {
		f := strings.Fields(v)
		if idx, _ := strconv.Atoi(f[0]); len(f) < 10 || idx < 29 {
			continue
		}
		w("import {\n  to = fs3900_rmon_alarm.alarm_%s\n  id = %q\n}", f[0], f[0])
		w("resource \"fs3900_rmon_alarm\" \"alarm_%s\" {", f[0])
		w("  index = %s", f[0])
		w("  variable = %q", f[1])
		w("  interval = %s", f[2])
		w("  sample_type = %q", f[3])
		w("  rising_threshold = %s", f[5])
		w("  rising_event = %s", f[6])
		w("  falling_threshold = %s", f[8])
		w("  falling_event = %s", f[9])
		if len(f) == 12 {
			w("  owner = %q", f[11])
		}
		w("}\n")
	}
	for _, name := range rc.InterfaceNames() {
		port, isEth := strings.CutPrefix(name, "ethernet ")
		if !isEth {
			continue
		}
		for _, l := range rc.LinesIn("interface " + name) {
			f := strings.Fields(l)
			if len(f) < 4 || f[0] != "rmon" || f[1] != "collection" {
				continue
			}
			idx, _ := strconv.Atoi(f[3])
			label := strings.ReplaceAll(port, "/", "_") + "_" + f[3]
			opts := map[string]string{}
			for i := 4; i+1 < len(f); i += 2 {
				opts[f[i]] = f[i+1]
			}
			switch {
			case f[2] == "history" && idx >= 57:
				w("import {\n  to = fs3900_rmon_history.history_%s\n  id = %q\n}", label, port+":"+f[3])
				w("resource \"fs3900_rmon_history\" \"history_%s\" {", label)
				w("  port = %q", port)
				w("  index = %s", f[3])
				w("  buckets = %s", opts["buckets"])
				w("  interval = %s", opts["interval"])
			case f[2] == "stats" && idx >= 29:
				w("import {\n  to = fs3900_rmon_statistics.stats_%s\n  id = %q\n}", label, port+":"+f[3])
				w("resource \"fs3900_rmon_statistics\" \"stats_%s\" {", label)
				w("  port = %q", port)
				w("  index = %s", f[3])
			default:
				continue
			}
			if opts["owner"] != "" {
				w("  owner = %q", opts["owner"])
			}
			w("}\n")
		}
	}
	singleton("dhcp_snooping", func() {
		w("  enabled = %t", flag("dhcp snooping"))
		vlans := []string{}
		for _, v := range global("dhcp snooping vlan") {
			if ids, err := cli.ParseVLANList(v); err == nil {
				for _, id := range ids {
					vlans = append(vlans, fmt.Sprint(id))
				}
			}
		}
		w("  vlans = %s", quoted(vlans))
	})
	singleton("lldp", func() {
		w("  tx_interval = %s", num("lldp timer msg-tx-interval", "30"))
		w("  tx_hold = %s", num("lldp msg-tx-hold", "4"))
		w("  reinit_delay = %s", num("lldp timer reinit-delay", "2"))
		w("  tx_delay = %s", num("lldp timer tx-delay", "2"))
		w("  notification_interval = %s", num("lldp notification-interval", "5"))
	})
	if flag("spanning-tree mode mstp") {
		region, revision := "", "0"
		instVLANs, instPrio := map[string][]string{}, map[string]string{}
		var order []string
		for _, l := range rc.LinesIn("spanning-tree mst configuration") {
			f := strings.Fields(l)
			switch {
			case len(f) == 2 && f[0] == "region":
				region = f[1]
			case len(f) == 2 && f[0] == "revision":
				revision = f[1]
			case len(f) == 4 && f[0] == "instance" && f[2] == "vlan":
				if _, seen := instVLANs[f[1]]; !seen {
					order = append(order, f[1])
				}
				if ids, err := cli.ParseVLANList(f[3]); err == nil {
					for _, id := range ids {
						instVLANs[f[1]] = append(instVLANs[f[1]], fmt.Sprint(id))
					}
				}
			case len(f) == 4 && f[0] == "instance" && f[2] == "priority":
				instPrio[f[1]] = f[3]
			}
		}
		w("import {\n  to = fs3900_mst_configuration.this\n  id = \"mst_configuration\"\n}")
		w("resource \"fs3900_mst_configuration\" \"this\" {")
		w("  region = %q", region)
		w("  revision = %s", revision)
		w("}\n")
		for _, id := range order {
			w("import {\n  to = fs3900_mst_instance.instance_%s\n  id = %q\n}", id, id)
			w("resource \"fs3900_mst_instance\" \"instance_%s\" {", id)
			w("  instance_id = %s", id)
			w("  vlans = [%s]", strings.Join(instVLANs[id], ", "))
			if p, ok := instPrio[id]; ok {
				w("  priority = %s", p)
			}
			w("}\n")
		}
		// Per-port cost and priority inside an instance. Instance 0's
		// priority is stp_port_priority of the interface.
		for _, name := range rc.InterfaceNames() {
			port, isEth := strings.CutPrefix(name, "ethernet ")
			if !isEth {
				continue
			}
			type cp struct{ cost, prio string }
			seen := map[string]*cp{}
			var ids []string
			for _, l := range rc.LinesIn("interface " + name) {
				f := strings.Fields(l)
				if len(f) != 5 || f[0] != "spanning-tree" || f[1] != "instance" {
					continue
				}
				if seen[f[2]] == nil {
					seen[f[2]] = &cp{}
					ids = append(ids, f[2])
				}
				if f[3] == "path-cost" {
					seen[f[2]].cost = f[4]
				} else if f[3] == "port-priority" {
					seen[f[2]].prio = f[4]
				}
			}
			for _, id := range ids {
				v := seen[id]
				if id == "0" && v.cost == "" {
					continue
				}
				label := strings.ReplaceAll(port, "/", "_") + "_" + id
				w("import {\n  to = fs3900_mst_port.port_%s\n  id = %q\n}", label, port+":"+id)
				w("resource \"fs3900_mst_port\" \"port_%s\" {", label)
				w("  port = %q", port)
				w("  instance_id = %s", id)
				if v.cost != "" {
					w("  path_cost = %s", v.cost)
				}
				if v.prio != "" {
					w("  port_priority = %s", v.prio)
				}
				w("}\n")
			}
		}
	}
	for n := 1; n <= 4; n++ {
		var sources []string
		direction, destination := "both", ""
		for _, v := range global(fmt.Sprintf("monitor session %d", n)) {
			f := strings.Fields(v)
			if len(f) < 4 {
				continue
			}
			if f[0] == "source" {
				sources = append(sources, cli.ParsePortList(f[3])...)
				if len(f) > 4 {
					direction = f[4]
				}
			} else if f[0] == "destination" {
				destination = f[3]
			}
		}
		if len(sources) == 0 || destination == "" {
			continue
		}
		w("import {\n  to = fs3900_mirror_session.session_%d\n  id = \"%d\"\n}", n, n)
		w("resource \"fs3900_mirror_session\" \"session_%d\" {", n)
		w("  session = %d", n)
		w("  sources = %s", quoted(sources))
		w("  direction = %q", direction)
		w("  destination = %q", destination)
		w("}\n")
	}
	for i, v := range global("mac-address-table static") {
		// <mac> interface ethernet <port> vlan <id> permanent
		f := strings.Fields(v)
		if len(f) < 6 || f[1] != "interface" || f[2] != "ethernet" || f[4] != "vlan" {
			continue
		}
		w("import {\n  to = fs3900_static_mac.mac_%d\n  id = %q\n}", i+1, f[0]+"/"+f[5])
		w("resource \"fs3900_static_mac\" \"mac_%d\" {", i+1)
		w("  mac = %q", f[0])
		w("  vlan_id = %s", f[5])
		w("  interface = %q", f[3])
		w("}\n")
	}
	views, viewOrder := map[string][2][]string{}, []string{}
	for _, v := range global("snmp-server view") {
		f := strings.Fields(v)
		if len(f) != 3 {
			continue
		}
		e, seen := views[f[0]]
		if !seen {
			viewOrder = append(viewOrder, f[0])
		}
		if f[2] == "included" {
			e[0] = append(e[0], f[1])
		} else {
			e[1] = append(e[1], f[1])
		}
		views[f[0]] = e
	}
	ident := func(name string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
				return r
			}
			return '_'
		}, name)
	}
	for _, name := range viewOrder {
		w("import {\n  to = fs3900_snmp_view.view_%s\n  id = %q\n}", ident(name), name)
		w("resource \"fs3900_snmp_view\" \"view_%s\" {", ident(name))
		w("  name = %q", name)
		w("  included = %s", quoted(views[name][0]))
		w("  excluded = %s", quoted(views[name][1]))
		w("}\n")
	}
	for _, v := range global("snmp-server group") {
		f := strings.Fields(v) // <name> v3 <level> [read V] [write V] [notify V]
		if len(f) < 3 || f[1] != "v3" {
			continue
		}
		label := ident(f[0] + "_" + f[2])
		w("import {\n  to = fs3900_snmp_group.group_%s\n  id = %q\n}", label, f[0]+"/"+f[2])
		w("resource \"fs3900_snmp_group\" \"group_%s\" {", label)
		w("  name = %q", f[0])
		w("  security_level = %q", f[2])
		for i := 3; i+1 < len(f); i += 2 {
			w("  %s_view = %q", f[i], f[i+1])
		}
		w("}\n")
	}
	if n := len(global("snmp-server usm-user")); n > 0 {
		w("# %d SNMP v3 users exist on the switch. Their keys are secrets, so they", n)
		w("# are not written here; declare them with fs3900_snmp_user (import id:")
		w("# the user name).\n")
	}
	if n := len(global("snmp-server trap target-address")); n > 0 {
		w("# %d SNMP trap targets exist on the switch. Their community strings are", n)
		w("# secrets, so they are not written here; declare them with")
		w("# fs3900_snmp_trap_target (import id: the address).\n")
	}
	if n := len(global("snmp-server community")); n > 0 {
		w("# %d SNMP communities exist on the switch. They are secrets, so they are", n)
		w("# not written here; declare the full set with fs3900_snmp_communities\n# (import id: any), or single ones with fs3900_snmp_community.\n")
	}

	for _, id := range rc.PortChannelIDs() {
		members := rc.ChannelMembers(id)
		mode := "static"
		if len(members) > 0 && rc.Interfaces["ethernet "+members[0]].ChannelMode == "auto" {
			mode = "lacp"
		}
		w("import {\n  to = fs3900_port_channel.po_%d\n  id = \"%d\"\n}", id, id)
		w("resource \"fs3900_port_channel\" \"po_%d\" {", id)
		w("  channel_id = %d", id)
		w("  mode = %q", mode)
		w("  members = %s", quoted(members))
		w("}\n")
	}

	for _, key := range rc.InterfaceNames() {
		name, ok := strings.CutPrefix(key, "ethernet ")
		if !ok {
			continue
		}
		ifc := rc.Interfaces[key]
		label := "eth_" + notIdent.ReplaceAllString(name, "_")
		mode := "hybrid"
		if ifc.Mode != nil {
			mode = *ifc.Mode
		}
		w("import {\n  to = fs3900_interface.%s\n  id = %q\n}", label, name)
		w("resource \"fs3900_interface\" %q {", label)
		w("  name = %q", name)
		if ifc.Description != nil {
			w("  description = %q", *ifc.Description)
		}
		w("  mode = %q", mode)
		switch mode {
		case "access":
			if ifc.AccessVLAN != nil {
				w("  access_vlan = %d", *ifc.AccessVLAN)
			}
		case "trunk":
			if ifc.NativeVLAN != nil {
				w("  native_vlan = %d", *ifc.NativeVLAN)
			}
			if ifc.TrunkAllowedAll {
				w("  trunk_allowed_all = true")
			} else {
				w("  trunk_allowed_vlans = %s", list(ifc.TrunkAllowedVLANs))
			}
		case "hybrid":
			if ifc.HybridPVID != nil {
				w("  native_vlan = %d", *ifc.HybridPVID)
			}
			if n := len(ifc.HybridUntaggedVLANs) + len(ifc.HybridTaggedVLANs) + len(ifc.HybridRemovedVLANs); n > 0 {
				untagged := ifc.HybridUntaggedVLANs
				if !has(ifc.HybridRemovedVLANs, 1) && !has(ifc.HybridTaggedVLANs, 1) && !has(untagged, 1) {
					untagged = append([]int{1}, untagged...) // implicit default membership
				}
				w("  hybrid_untagged_vlans = %s", list(untagged))
				w("  hybrid_tagged_vlans = %s", list(ifc.HybridTaggedVLANs))
			}
		}
		if ifc.MTU != nil {
			w("  mtu = %d", *ifc.MTU)
		}
		if ifc.Shutdown {
			w("  shutdown = true")
		}
		if ifc.NoNegotiation {
			w("  negotiation = false")
		}
		if ifc.SpeedDuplex != nil {
			w("  speed_duplex = %q", *ifc.SpeedDuplex)
		}
		if ifc.MACACLIn != "" {
			w("  mac_acl_in = %q", ifc.MACACLIn)
		}
		if ifc.MACACLOut != "" {
			w("  mac_acl_out = %q", ifc.MACACLOut)
		}
		if ifc.IPACLIn != "" {
			w("  ip_acl_in = %q", ifc.IPACLIn)
		}
		if ifc.IPACLOut != "" {
			w("  ip_acl_out = %q", ifc.IPACLOut)
		}
		if ifc.FlowControl {
			w("  flow_control = true")
		}
		if ifc.RateLimitInput != 0 {
			w("  rate_limit_input = %d", ifc.RateLimitInput)
		}
		if ifc.RateLimitOutput != 0 {
			w("  rate_limit_output = %d", ifc.RateLimitOutput)
		}
		if ifc.NoLinkTraps {
			w("  link_traps = false")
		}
		if ifc.PortSecurity {
			w("  port_security = true")
		}
		if ifc.PortSecurityMaxMAC != 0 {
			w("  port_security_max_mac = %d", ifc.PortSecurityMaxMAC)
		}
		if ifc.PortSecurityAction != "" {
			w("  port_security_action = %q", ifc.PortSecurityAction)
		}
		if ifc.LoopbackDetect {
			w("  loopback_detection = true")
		}
		if ifc.STPEdgePort != "" {
			w("  stp_edge_port = %q", ifc.STPEdgePort)
		}
		if ifc.STPBPDUGuard {
			w("  stp_bpdu_guard = true")
		}
		if ifc.STPDisabled {
			w("  stp_enabled = false")
		}
		if ifc.STPPathCost != 0 {
			w("  stp_path_cost = %d", ifc.STPPathCost)
		}
		if ifc.STPPortPriority != nil {
			w("  stp_port_priority = %d", *ifc.STPPortPriority)
		}
		if ifc.STPLinkType != "" {
			w("  stp_link_type = %q", ifc.STPLinkType)
		}
		if ifc.LLDPMode != "" {
			w("  lldp = %q", ifc.LLDPMode)
		}
		if ifc.LLDPNoNotification {
			w("  lldp_notification = false")
		}
		if len(ifc.LLDPTLVsOff) > 0 {
			w("  lldp_tlvs_disabled = %s", quoted(ifc.LLDPTLVsOff))
		}
		if len(ifc.CapabilitiesOn) > 0 {
			w("  capabilities_enabled = %s", quoted(ifc.CapabilitiesOn))
		}
		if len(ifc.CapabilitiesOff) > 0 {
			w("  capabilities_disabled = %s", quoted(ifc.CapabilitiesOff))
		}
		if ifc.DHCPSnoopTrust {
			w("  dhcp_snooping_trust = true")
		}
		if ifc.DHCPSnoopMaxNum != 0 {
			w("  dhcp_snooping_max_clients = %d", ifc.DHCPSnoopMaxNum)
		}
		if ifc.STPRootGuard {
			w("  stp_root_guard = true")
		}
		for _, kind := range []string{"broadcast", "multicast", "unknown-unicast"} {
			if pps, ok := ifc.StormControl[kind]; ok {
				w("  storm_control_%s = %d", strings.ReplaceAll(kind, "-", "_"), pps)
			}
		}
		if x := cli.ParsePortExtras(ifc.Lines); true {
			if x.QosTrust != cli.DefaultQoSTrust {
				w("  qos_trust_mode = %q", x.QosTrust)
			}
			if x.DefaultPrio != 0 {
				w("  default_priority = %d", x.DefaultPrio)
			}
			if x.QueueMode != cli.DefaultQueueMode {
				w("  queue_mode = %q", x.QueueMode)
			}
			if fmt.Sprint(x.QueueWeights) != fmt.Sprint(cli.DefaultQueueWeights) {
				w("  queue_weights = [%s]", strings.ReplaceAll(strings.Trim(fmt.Sprint(x.QueueWeights), "[]"), " ", ", "))
			}
			if x.VoiceMode != "" {
				w("  voice_vlan_mode = %q", x.VoiceMode)
				w("  voice_vlan_rule_oui = %t", x.VoiceOUI)
				w("  voice_vlan_rule_lldp = %t", x.VoiceLLDP)
			}
			if x.VoiceSecurity {
				w("  voice_vlan_security = true")
			}
			if x.VoiceCoS != cli.DefaultVoiceCoS {
				w("  voice_vlan_cos = %d", x.VoiceCoS)
			}
			if x.ArpTrust {
				w("  arp_inspection_trust = true")
			}
			if x.ArpRate != cli.DefaultARPRate {
				w("  arp_inspection_rate_limit = %d", x.ArpRate)
			}
			if x.SourceGuard != "" {
				w("  ip_source_guard = %q", x.SourceGuard)
			}
			for _, table := range cli.QoSMapTables {
				if entries := x.QoSMaps[table]; len(entries) > 0 {
					keys := make([]string, 0, len(entries))
					for k := range entries {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					w("  qos_%s = {", strings.ReplaceAll(table, "-", "_"))
					for _, k := range keys {
						w("    %q = %q", k, entries[k])
					}
					w("  }")
				}
			}
			if strings.Join(x.QoSIPPrec, ",") != strings.Join(cli.DefaultQoSIPPrec, ",") {
				w("  qos_ip_prec_dscp = %s", quoted(x.QoSIPPrec))
			}
			if x.SourceTable != cli.DefaultSourceTable {
				w("  ip_source_guard_table = %q", x.SourceTable)
			}
			if x.SourceMaxACL != cli.DefaultSourceMax {
				w("  ip_source_guard_max_acl_bindings = %d", x.SourceMaxACL)
			}
			if x.SourceMaxMAC != cli.DefaultSourceMax {
				w("  ip_source_guard_max_mac_bindings = %d", x.SourceMaxMAC)
			}
			if x.IPv6SourceGuard {
				w("  ipv6_source_guard = true")
			}
			if x.IPv6SourceMax != cli.DefaultIPv6SourceMax {
				w("  ipv6_source_guard_max_bindings = %d", x.IPv6SourceMax)
			}
		}
		w("  power_save = %t", ifc.PowerSave)
		w("}\n")
	}
	return b.String()
}

func has(ids []int, id int) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
