# Goals

## Current

Done on 2026-12-17, with the operator at the console: spanning tree mode and
on/off, the lockout guards, the assumed removal forms, ACL binding, NTP,
user accounts, management client filters and the out-of-band address. The
NTP servers stay as they are, and the running-config is not to be saved by
us: the user tracks the saved config elsewhere (decided 2026-12-17).

Done on 2026-12-16: every command the provider sends, every resource, import
and save verified on the live switch; switch left identical to its baseline.

Next, in order:

1. Decide where the real switch's HCL lives, generate it with
   `fs3900hcl`, import, and commit it. Import and an empty plan were
   already verified on the live switch.
2. Strict error detection is the default since 2026-12-17.
3. Provider-level acceptance tests in Go (currently `e2e_fake.sh` covers the
   resources end to end, unit tests cover the session and parser).

Started 2026-12-17 on the future-work list, in this order: CoS/QoS, Voice
VLAN, MLD, DAI, Source Guard. Done the same day as far as the "Left to
`fs3900_config_lines`" list below says.

Also done 2026-12-17: DoS protection, CPU guard and the CPU/memory alarm
thresholds, RMON events, alarms and per-port collections.

Standing rule from the user (2026-12-17): every new resource is checked on
the real switch, import included; the fake alone does not count.

Moved into the provider afterwards (2026-12-17): the ARP inspection log
buffer, ARP access lists and their filters, source guard table and limits,
IPv6 source guard, the per-port QoS mapping tables and the switch-wide
queue map.

Left to `fs3900_config_lines` inside those five: class maps and policy maps
(`class-map`, `policy-map`, `service-policy`; the user agreed to leave
them), and the two MLD options the switch never prints.

## Coverage roadmap (agreed with the user 2026-12-16)

The web UI lists 61 feature areas. Typed support today: Vlan (static VLANs
and port membership) and Port (description, shutdown, negotiation, MTU,
power-save), both partial.

Build order:

1. **Generic `fs3900_config_lines` resource** (done): raw config lines
   for one context, read back from the running-config. Covers the long tail.
2. Typed resources for what this switch's config uses today.
   Done: Time Setting (`fs3900_time`), DNS (`fs3900_dns`), location, contact,
   LLDP system name and Jumbo Frame (`fs3900_system`), Log Management
   (`fs3900_logging`), service toggles (`fs3900_services`), SNMP communities
   (`fs3900_snmp_community`).
   Hostname is in `fs3900_system` too.
   Done 2026-12-17: SNMP trap receivers (`fs3900_snmp_trap_target`), LLDP
   timers (`fs3900_lldp`) and per-port LLDP mode.
   Also done 2026-12-17: SNMP v3 (`fs3900_snmp_view`, `fs3900_snmp_group`,
   `fs3900_snmp_user`), per-port LLDP TLVs and notification, advertised
   port capabilities.
   Speed/duplex, flow control, rate limits, storm control and per-port link
   traps are done.
3. Common L2 features not in use here yet.
   Done: link aggregation (`fs3900_port_channel`, static and LACP), Storm
   Control (on `fs3900_interface`), Spanning Tree (`fs3900_spanning_tree`
   plus edge port and guards per port).
   Loopback Detection, IGMP Snooping and DHCP Snooping (global switches),
   Port Security, static MAC entries, Port Mirroring.
   IP access lists (`fs3900_acl`), bound to ports through
   `fs3900_interface` (`ip_acl_in`, `ip_acl_out`).
   Done 2026-12-17: MAC ACLs and their binding, DHCP snooping per VLAN,
   trusted ports and client limit, IGMP snooping version and per VLAN, MSTP
   region and instances (`fs3900_mst_configuration`, `fs3900_mst_instance`),
   per-port STP on/off, path cost, priority and link type, static MAC import.
   Also done 2026-12-17: IGMP querier, switch-wide and per-VLAN options
   (`fs3900_igmp_snooping_vlan`), per-port MSTP instance cost and priority
   (`fs3900_mst_port`). IPv6 management filter ranges do not exist on this
   firmware. This closes the gaps inside existing features.
   The user has allowed global settings to be changed live (2026-12-16);
   spanning tree is on, in RSTP mode.
4. **Last**, because a mistake locks everyone out (user: "yes, but only at
   the end").
   Done, with guards: IP Configuration (`fs3900_vlan_interface`), Static
   Routes (`fs3900_static_route`).
   Done 2026-12-17: Management Address (`fs3900_management_address`, the
   out-of-band port), User Management (`fs3900_user`), Login IP Management
   (`fs3900_management_filter`).

Done 2026-12-25, requested by the deployment that uses the provider: the full
set of SNMP communities (`fs3900_snmp_communities`), the SNMP agent in
`fs3900_services`, v3 users from write-only passwords, the login keys data
source, and a login error that names the keys offered. Import of a single
community was dropped: the full set covers it.
Writing login keys is left out: the switch fetches them from a TFTP or FTP server, and a
mistake can lock out the provider's own account.

In progress 2026-12-26: `fs3900_vlan_interface_ipv6`, requested by the same
deployment. Built and checked against the fake; the live tofu cycle is open.

Future work, as listed by the user on 2026-12-16. Done since (2026-12-17):
MLD, Voice VLAN, DAI, Source Guard (IPv4/IPv6), DoS Protection, CPU Guard,
CoS/QoS (without class and policy maps), RMON.

Not started, and what each would need beyond this one switch:

- UDLD: a neighbour on a live link.
- ERPS: a ring of at least two switches.
- OAM, CFM, L2PT: a peer device.
- Cluster: other FS switches.
- PPPoE intermediate agent: PPPoE clients and a server.
- AAA: a RADIUS or TACACS+ server; also the riskiest, since a mistake can
  lock out logins, the provider's own included.
- Web/MAC Authentication: a RADIUS server and a client on a port.
- QinQ, MVR (IPv4/IPv6), Application Filtering: nothing extra to build and
  check as configuration; they were simply last in the order. Seeing them
  act needs traffic through a second device (QinQ) or a multicast source
  and receivers (MVR).
- Class maps and policy maps: left to `fs3900_config_lines` by decision;
  whether that resource can carry their nested contexts is untried.
- MLD `proxy-reporting` and `unsolicited-report-interval`: accepted but
  never printed, so neither a typed resource nor `fs3900_config_lines`
  can manage them.

Intentionally unsupported (user decision 2026-12-16):

- Ping Diagnostics: an action, not configuration.
- ARP Table: live state.
- Stacking: changes need reboots.
- PoE: the S3900-24T4S has no PoE capability.
- HTTPS certificate upload: we do not know which certificates the switch
  accepts (see `../fs_switch_try_new_cert/`).
- User Management clear-text passwords: the switch only exposes a hash, so
  a clear-text argument would drift. `fs3900_user` takes the hash itself.

## Known gaps left as they are

- LACP is not tested end to end: the switch does not aggregate with itself,
  and the user decided (2026-12-17) to skip a test against a partner device.
  Creating, reading and removing LACP groups is verified.
- Many features were verified as configuration only (accepted, printed,
  removed, imported), not by their effect on traffic. The list is under
  "Still assumptions" in `AGENTS.md`, and each affected resource says so
  in its description.

## Later / not started

- Packaging: versioned builds, registry or filesystem mirror layout.
