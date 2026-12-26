![FS S3900-24T4S switch, front view](docs/images/fs-s3900-24t4s.png)

This Repo holds a Terraform/OpenTofu provider for interacting with an FS3900 Switch, along with a cli for its operations, mostly independent of the provider.

An FS3900 switch can only really be interacted with either over its Web UI, or over SSH, and they have a very strange OS which requires the use of `expect` and other tools to automate, unless you want to interact with a stateful menu. 

This repo aims to provide Terraform declarative state handling for this switch. 

It has been tested on a live switch, but some features are not implemented, mostly ones requiring a second switch, a peer device, or requiring the ISP carrier have certain supplied settings. 

This provider is tested against FSOS Operation Code 1.7.7 with Loader 1.4, and Hardware 1.0. A different firmware may print commands differently, and thus behavior may be incongruent. 

## Switch documentation

- [FS S3900 Series Switches Data Sheet](https://resource.fs.com/mall/doc/20221221111729vhxmx9.pdf) (PDF, FS)
- [FS S3900 series manual](https://www.manualslib.com/guide/3652611/fs-s390o-24t4s-r-s3900-24f4s-r-s3900-48t6s-r-s3900-series-manual.html) (ManualsLib)

## What is supported

Status:

- **Blank**: tested. Run on the real switch through the provider: create,
  read back, update, import and remove.
- **Config only**: the same, but the feature was never seen doing its job,
  because the test ports had no link, no such traffic arrived, or no
  partner device was attached.
- **No**: not implemented.

### Provider resources

| Feature | Resource | Status |
|---|---|---|
| VLAN database (id, name) | `fs3900_vlan` | |
| Port: description, mode, access / native / trunk / hybrid VLANs, MTU, shutdown, negotiation, speed and duplex, flow control, advertised capabilities, power-save, link traps | `fs3900_interface` | |
| Port: spanning tree edge port, BPDU guard, root guard, cost, priority, link type, on/off | `fs3900_interface` | |
| Port: LLDP mode, notification, TLVs | `fs3900_interface` | |
| Port: rate limits, storm control, port security, loopback detection | `fs3900_interface` | Config only |
| Port: access list bindings, QoS trust mode, default priority, queue mode and weights, QoS mapping tables | `fs3900_interface` | Config only |
| Port: voice VLAN, ARP inspection trust and rate, IP and IPv6 source guard, DHCP snooping trust and client limit | `fs3900_interface` | Config only |
| Link aggregation, static | `fs3900_port_channel` | |
| Link aggregation, LACP | `fs3900_port_channel` | Config only (no partner device) |
| Spanning tree: on/off, STP / RSTP / MSTP, priority, timers | `fs3900_spanning_tree` | |
| MSTP region name and revision | `fs3900_mst_configuration` | |
| MSTP instance: VLANs, priority | `fs3900_mst_instance` | |
| MSTP per-port cost and priority in an instance | `fs3900_mst_port` | Config only |
| LLDP timers | `fs3900_lldp` | |
| Loopback detection: on/off, timers | `fs3900_loopback_detection` | Config only |
| IGMP snooping: on/off, version, VLANs, querier, switch-wide options | `fs3900_igmp_snooping` | |
| IGMP snooping per VLAN: fast leave, timers, router ports, static groups | `fs3900_igmp_snooping_vlan` | Config only |
| MLD snooping: on/off, version, querier, timers | `fs3900_mld_snooping` | Config only |
| MLD snooping per VLAN | `fs3900_mld_snooping_vlan` | Config only |
| DHCP snooping: on/off, VLANs | `fs3900_dhcp_snooping` | Config only |
| Voice VLAN: id, aging, phone address ranges | `fs3900_voice_vlan` | Config only |
| Dynamic ARP inspection: on/off, VLANs, checks, filters, log buffer | `fs3900_arp_inspection` | Config only |
| IP source guard static entries | `fs3900_ip_source_binding` | Config only |
| IPv6 source guard static entries | `fs3900_ipv6_source_binding` | Config only |
| Access lists: IP standard, IP extended, MAC, ARP | `fs3900_acl` | Config only |
| Egress queue of each priority | `fs3900_qos_queue_map` | Config only |
| DoS protection | `fs3900_dos_protection` | Config only |
| CPU guard | `fs3900_cpu_guard` | Config only |
| CPU and memory alarm thresholds | `fs3900_utilization_alarm` | Config only |
| RMON events, alarms, history, statistics | `fs3900_rmon_event`, `fs3900_rmon_alarm`, `fs3900_rmon_history`, `fs3900_rmon_statistics` | Config only |
| Static MAC table entries | `fs3900_static_mac` | |
| Port mirroring | `fs3900_mirror_session` | |
| Switch IPv4 address in a VLAN | `fs3900_vlan_interface` | |
| Switch IPv6 addresses in a VLAN | `fs3900_vlan_interface_ipv6` | Config only |
| Static routes | `fs3900_static_route` | |
| Local login accounts (password as the stored hash) | `fs3900_user` | |
| Allowed client ranges for web UI, SNMP, Telnet (IPv4) | `fs3900_management_filter` | |
| Out-of-band management port address | `fs3900_management_address` | |
| NTP, SNTP, time zone | `fs3900_time` | |
| DNS client | `fs3900_dns` | |
| Hostname, location, contact, LLDP system name, jumbo frames | `fs3900_system` | |
| Logging and remote syslog servers | `fs3900_logging` | |
| SSH, Telnet, HTTP, HTTPS servers and SNMP agent on/off | `fs3900_services` | |
| SNMP v1/v2c communities and trap receivers | `fs3900_snmp_communities` (the full set), `fs3900_snmp_community`, `fs3900_snmp_trap_target` | |
| SNMP v3 views, groups, users | `fs3900_snmp_view`, `fs3900_snmp_group`, `fs3900_snmp_user` | |
| Any other config line, as the switch prints it | `fs3900_config_lines` | |
| Save running-config to startup-config | `fs3900_save_config` | |
| Read the running-config (data source) | `fs3900_running_config` | |
| Read the SSH keys login accounts accept (data source) | `fs3900_login_keys` | |

### Not implemented

| Feature | Status |
|---|---|
| QinQ, MVR, Application Filtering | No |
| Class maps and policy maps | No |
| UDLD | No |
| ERPS | No |
| OAM, CFM, L2PT | No |
| Cluster | No |
| PPPoE intermediate agent | No |
| AAA (RADIUS, TACACS+) | No |
| Web and MAC authentication | No |
| MLD `proxy-reporting`, `unsolicited-report-interval` | No |
| Clear-text user passwords | No, by design |
| Adding or removing accounts' SSH login keys (the switch fetches them from a TFTP or FTP server) | No |
| HTTPS certificate upload | No, by design |
| Stacking | No, by design |
| PoE | No, by design |
| Ping, ARP table | No, by design |

### Command-line tools

| Command | What it does |
|---|---|
| `fs3900cli <command...>` | Run one exec-mode command, such as `show version` |
| `fs3900cli -configure "<context>;<context>" <command...>` | Run config commands inside a context, such as `interface ethernet 1/5` |
| `fs3900cli -global <command...>` | Run config commands in global config mode |
| `fs3900cli -parse` | Print a summary of the parsed running-config |
| `fs3900cli -save [file]` | `copy running-config startup-config` |
| `fakeswitch -config <file>` | Run an imitation of the switch's CLI over SSH, for tests |
| `fs3900hcl` | Print import blocks and resources for the switch as it is now (read-only) |

All of them connect as the `FS3900_*` environment variables say.

### Library (`libfs3900/cli`)

The library sends what it is given and parses what the switch prints. It
does not know which commands a change needs; that is in the provider.

| Function | What it does |
|---|---|
| `ConfigFromEnv()` | Connection settings from the `FS3900_*` environment variables |
| `New(Config)` | A session; connects on first use, one command at a time |
| `Client.Exec` | Run one exec-mode command and return its output |
| `Client.Configure` | Enter config mode and the given contexts, run commands, return to exec mode; stops at the first rejected command |
| `Client.ConfigureDropping` | The same for a command that makes the switch close the session |
| `Client.RunningConfig` | Fetch and parse `show running-config`; cached until the next write |
| `Client.Invalidate` | Drop that cache |
| `Client.SaveConfig` | `copy running-config startup-config`, answering the file name question |
| `Client.ActiveConfigFile` | Name of the startup config file the switch boots from |
| `Client.PeerIP` | The switch address this session is connected to |
| `Client.Username` | The account the session logs in as |
| `Client.Close` | End the SSH session |
| `ParseRunningConfig` | Parse running-config text without a session |
| `RunningConfig.VLANIDs`, `InterfaceNames`, `PortChannelIDs`, `ChannelMembers` | What exists on the switch |
| `RunningConfig.VLANUsers` | Interfaces that refer to a VLAN |
| `RunningConfig.LinesIn` | Raw lines of the global config or of one block |
| `ParsePortExtras`, `ParseQoSMapLine` | Decode a port's QoS, voice VLAN, ARP inspection and source guard lines |
| `ParseVLANList`, `FormatVLANList`, `ParsePortList` | Convert lists such as `900,1000-1002` and `1/9,11-12` |
| `NormalizeLine` | Collapse whitespace so config lines can be compared |

`libfs3900/fakeswitch` is the imitation switch as a Go package: `New`,
`Start`, `LoadConfig`, `Addr`, `HostKey`, `RunningConfig`, `History`,
`Saves`, `SavedTo`, `Close`.
