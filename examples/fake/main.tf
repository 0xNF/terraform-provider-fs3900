# Exercises every resource against the fake switch:
#   go run ./libfs3900/cmd/fakeswitch -config ../hardware/fs3900_24T4S/startup1.cfg
# then export the FS3900_* variables it prints.
terraform {
  required_providers {
    fs3900 = { source = "0xNF/fs3900" }
  }
}

provider "fs3900" {}

variable "scratch_name" {
  type    = string
  default = "Scratch"
}

# Destroying fs3900_interface leaves the port as it is, and a VLAN that ports
# still use cannot be destroyed. Apply with attach=false first to move the
# ports off the scratch VLAN.
variable "attach" {
  type    = bool
  default = true
}

variable "trunk_all" {
  type    = bool
  default = true
}

variable "trunk_vlans" {
  type    = set(number)
  default = [1016, 1032, 2000]
}

resource "fs3900_vlan" "scratch" {
  vlan_id = 2000
  name    = var.scratch_name
}

# Adopts a spare port and manages only what is set here.
resource "fs3900_interface" "spare" {
  name        = "1/5"
  description = "tofu test port"
  mode        = "access"
  access_vlan = var.attach ? fs3900_vlan.scratch.vlan_id : 100
  power_save  = false
}

resource "fs3900_interface" "trunk" {
  name                = "1/6"
  description         = "tofu test trunk"
  mode                = "trunk"
  trunk_allowed_vlans = var.trunk_vlans
  mtu                 = 9014
  depends_on          = [fs3900_vlan.scratch]
}

# Hybrid port: one untagged VLAN (PVID) plus explicit tagged and untagged
# memberships. A hybrid port is an untagged member of VLAN 1 unless removed.
resource "fs3900_interface" "hybrid" {
  name                  = "1/7"
  mode                  = "hybrid"
  native_vlan           = var.attach ? fs3900_vlan.scratch.vlan_id : 1
  hybrid_untagged_vlans = var.attach ? [1, fs3900_vlan.scratch.vlan_id] : [1]
  hybrid_tagged_vlans   = [1016]
}

# Trunk carrying every VLAN, or an exact list when trunk_all is off. The
# native VLAN (100 here) is never part of the list.
resource "fs3900_interface" "uplink" {
  name                = "1/8"
  mode                = "trunk"
  native_vlan         = 100
  trunk_allowed_all   = var.trunk_all
  trunk_allowed_vlans = var.trunk_all ? [] : [1016, 1032]
  shutdown            = true
  negotiation         = false
  speed_duplex        = "10full"
  ip_acl_in           = fs3900_acl.ssh.name
  flow_control        = true

  stp_edge_port  = "on"
  stp_bpdu_guard = true

  port_security         = true
  port_security_max_mac = 5
  port_security_action  = "trap-and-shutdown"
  loopback_detection    = true

  rate_limit_input        = 64000
  link_traps              = false
  storm_control_broadcast = 500
}

variable "ntp_servers" {
  type    = list(string)
  default = ["192.0.2.1", "192.0.2.2"]
}

resource "fs3900_time" "this" {
  ntp_enabled = true
  ntp_servers = var.ntp_servers
  timezone    = "GMT-0930-Taiohae"
}

resource "fs3900_dns" "this" {
  lookup  = true
  servers = ["192.0.2.53"]
  domain  = "example.net"
}

variable "hostname" {
  type    = string
  default = "lab"
}

# Only these two are managed here; contact and the rest are left as they are.
# The hostname changes the CLI prompt mid-session, which the provider follows.
resource "fs3900_system" "this" {
  hostname = var.hostname
  location = "Lab rack 2"
}

resource "fs3900_logging" "this" {
  servers = ["192.0.2.9"]
}

# ssh cannot be turned off through the provider, which depends on it.
resource "fs3900_services" "this" {
  ssh    = true
  telnet = false
  https  = true
}

variable "snmp_community" {
  type      = string
  sensitive = true
  default   = "example-not-a-secret"
}

resource "fs3900_snmp_community" "monitoring" {
  community = var.snmp_community
  access    = "ro"
}

resource "fs3900_config_lines" "sntp_poll" {
  lines = ["sntp poll 64"]
}

# Raw lines for features without a typed resource. Each line is written the
# way `show running-config` prints it.
resource "fs3900_config_lines" "spare_port_extras" {
  context = "interface ethernet 1/9"
  lines   = ["capabilities symmetric", "lldp tlv med civic-addr country US"]
}

resource "fs3900_save_config" "this" {
  triggers = {
    spare = jsonencode(fs3900_interface.spare)
    trunk = jsonencode(fs3900_interface.trunk)
    vlan  = jsonencode(fs3900_vlan.scratch)
    more  = jsonencode([fs3900_interface.hybrid, fs3900_interface.uplink])
    raw   = jsonencode([fs3900_config_lines.sntp_poll, fs3900_config_lines.spare_port_extras])
    glob  = jsonencode([fs3900_time.this, fs3900_dns.this, fs3900_system.this, fs3900_logging.this, fs3900_services.this])
    snmp  = fs3900_snmp_community.monitoring.access
  }
}

data "fs3900_running_config" "now" {}

# Ports only: the port-channel made below would otherwise change the count
# between the plan and the apply that creates it.
output "port_count" {
  value = length([for i in data.fs3900_running_config.now.interfaces : i if startswith(i, "ethernet ")])
}

# Link aggregation. The group's VLAN settings go on its own fs3900_interface;
# the switch copies them to the member ports.
variable "lag_members" {
  type    = list(string)
  default = ["1/11", "1/12"]
}

resource "fs3900_port_channel" "lag" {
  channel_id = 6
  mode       = "static"
  members    = var.lag_members
}

resource "fs3900_interface" "lag" {
  name                = "port-channel ${fs3900_port_channel.lag.channel_id}"
  description         = "tofu lag"
  mode                = "trunk"
  native_vlan         = 100
  trunk_allowed_vlans = [1016]
}

variable "stp_mode" {
  type    = string
  default = "rstp"
}

resource "fs3900_spanning_tree" "this" {
  mode       = var.stp_mode
  priority   = 28672
  hello_time = 3
}

resource "fs3900_loopback_detection" "this" {
  enabled           = true
  recovery_interval = 120
}

resource "fs3900_igmp_snooping" "this" {
  enabled = true
  version = 3
  vlans   = [fs3900_vlan.scratch.vlan_id]

  # The switch answers IGMP queries itself unless told not to.
  querier                = false
  mrouter_aging_interval = 200
}

# Options of one VLAN. Whether snooping runs there is `vlans` above.
resource "fs3900_igmp_snooping_vlan" "scratch" {
  vlan_id         = fs3900_vlan.scratch.vlan_id
  fast_leave      = true
  query_interval  = var.igmp_query_interval
  proxy_reporting = "enable"
  static_groups   = ["239.1.1.1 interface ethernet 1/13"]
}

variable "igmp_query_interval" {
  type    = number
  default = 100
}

# Snooping acts in the listed VLANs; server replies are only accepted on
# trusted ports (dhcp_snooping_trust on fs3900_interface.extras below).
resource "fs3900_dhcp_snooping" "this" {
  enabled = false
  vlans   = [100, fs3900_vlan.scratch.vlan_id]
}

resource "fs3900_lldp" "this" {
  tx_interval = 60
  tx_hold     = 5
}

resource "fs3900_snmp_trap_target" "nms" {
  address   = "192.0.2.50"
  community = "tofu-traps"
}

# A MAC access list, and a port with the less common per-port settings.
resource "fs3900_acl" "mac" {
  name  = "tofu-mac"
  type  = "mac"
  rules = ["permit host 00-11-22-aa-bb-55 any", "deny any any"]
}

resource "fs3900_interface" "extras" {
  name                      = "1/13"
  mac_acl_in                = fs3900_acl.mac.name
  stp_path_cost             = 12345
  stp_port_priority         = 64
  stp_link_type             = "shared"
  lldp                      = "rxonly"
  dhcp_snooping_trust       = true
  dhcp_snooping_max_clients = 5
  lldp_notification         = false
  lldp_tlvs_disabled        = ["basic system-name", "med ext-power", "med med-cap"]
  capabilities_enabled      = ["flowcontrol"]
  capabilities_disabled     = ["10half"]

  # QoS: trust the DSCP field, queues 6 and 7 strictly first.
  qos_trust_mode   = "dscp"
  default_priority = 3
  queue_mode       = "strict-wrr 0 0 0 0 0 0 1 1"
  queue_weights    = [1, 2, 3, 4, 5, 6, 7, 8]

  # Phones are recognised by LLDP only and moved to the voice VLAN.
  voice_vlan_mode      = "auto"
  voice_vlan_rule_lldp = true
  voice_vlan_rule_oui  = false
  voice_vlan_security  = true
  voice_vlan_cos       = 5
  depends_on           = [fs3900_voice_vlan.this]

  # Only the bound host below may send from this port; its ARP is limited.
  ip_source_guard           = "sip-mac"
  ip_source_guard_table     = "acl"

  # Mapping tables hold only what differs from the switch's defaults.
  qos_cos_dscp                = { "0 0" = "3 1", "1 1" = "3 1", "5 1" = "4 0" }
  qos_dscp_mutation           = { "10" = "5 1", "12" = var.qos_alt ? "6 0" : "5 1" }
  qos_dscp_cos                = { "2 0" = "4 1" }
  qos_default_drop_precedence = { "3" = "1" }
  qos_ip_port_dscp            = { "tcp 5060" = "5 0", "udp 5060" = "5 1" }
  qos_ip_prec_dscp            = var.qos_alt ? ["0 0", "1 0", "2 0", "3 0", "4 0", "5 0", "6 0", "7 0"] : ["1 0", "0 0", "2 0", "3 0", "4 0", "5 0", "6 0", "7 0"]
  ipv6_source_guard         = true

  ip_source_guard_max_acl_bindings = 12
  ipv6_source_guard_max_bindings   = 3
  arp_inspection_rate_limit = var.arp_rate
}

variable "arp_rate" {
  type    = number
  default = 100
}

resource "fs3900_voice_vlan" "this" {
  vlan_id = fs3900_vlan.scratch.vlan_id
  aging   = 100
  ouis    = ["00-11-22-00-00-00 FF-FF-FF-00-00-00"]
}

resource "fs3900_arp_inspection" "this" {
  enabled  = true
  vlans    = [fs3900_vlan.scratch.vlan_id]
  validate = var.arp_checks

  # An ARP access list decides first; `static` would make it decide alone.
  filters             = ["${fs3900_acl.arp.name} vlan ${fs3900_vlan.scratch.vlan_id}${var.arp_static ? " static" : ""}"]
  log_buffer_logs     = 5
  log_buffer_interval = var.arp_log_interval
}

variable "arp_static" {
  type    = bool
  default = false
}

variable "arp_log_interval" {
  type    = number
  default = 10
}

resource "fs3900_acl" "arp" {
  name = "tofu-arp"
  type = "arp"
  rules = [
    "permit ip host 192.0.2.1 any mac host 00-11-22-aa-bb-55 any",
    "deny ip any any mac any any",
  ]
}

resource "fs3900_ipv6_source_binding" "host" {
  mac        = "00-11-22-aa-bb-55"
  ip_address = "2001:db8::9"
  vlan_id    = fs3900_vlan.scratch.vlan_id
  port       = fs3900_interface.extras.name
}

variable "arp_checks" {
  type    = set(string)
  default = ["dst-mac", "ip", "src-mac"]
}

resource "fs3900_ip_source_binding" "host" {
  mac        = "00-11-22-aa-bb-55"
  ip_address = "192.0.2.9"
  vlan_id    = fs3900_vlan.scratch.vlan_id
  port       = fs3900_interface.extras.name
}

resource "fs3900_dos_protection" "this" {
  land             = true
  tcp_null_scan    = true
  tcp_syn_fin_scan = true
  tcp_xmas_scan    = true
}

resource "fs3900_cpu_guard" "this" {
  enabled        = true
  high_watermark = var.cpu_high
  low_watermark  = var.cpu_low
  trap           = true
}

variable "cpu_high" {
  type    = number
  default = 80
}

variable "cpu_low" {
  type    = number
  default = 65
}

resource "fs3900_utilization_alarm" "this" {
  cpu_rising  = 95
  cpu_falling = 85
}

# RMON: sample a counter of port 1/13 and log when it crosses a threshold.
# Indexes start above the switch's built-in entries.
resource "fs3900_rmon_event" "log" {
  index          = 5
  log            = true
  trap_community = "tofu-trap"
  description    = "tofu-event"
}

resource "fs3900_rmon_alarm" "in_octets" {
  index             = 30
  variable          = "1.3.6.1.2.1.2.2.1.10.13"
  interval          = 30
  rising_threshold  = var.rmon_rising
  rising_event      = fs3900_rmon_event.log.index
  falling_threshold = 10
}

variable "rmon_rising" {
  type    = number
  default = 100
}

resource "fs3900_rmon_history" "extras" {
  port     = fs3900_interface.extras.name
  index    = 60
  buckets  = 10
  interval = 60
  owner    = "tofu"
}

resource "fs3900_rmon_statistics" "extras" {
  port  = fs3900_interface.extras.name
  index = 30
}

# MLD snooping has no per-VLAN switch; the per-VLAN resource holds options.
resource "fs3900_mld_snooping" "this" {
  enabled           = true
  querier           = true
  robustness        = 3
  unknown_multicast = "flood"
}

resource "fs3900_mld_snooping_vlan" "scratch" {
  vlan_id       = fs3900_vlan.scratch.vlan_id
  fast_leave    = true
  static_groups = ["ff05::1:3 interface ethernet 1/13"]
}

# SNMP v3: a view, a group that may read it, and a user in the group. The
# keys are what the switch prints after `encrypted`; these are made up.
resource "fs3900_snmp_view" "mib2" {
  name     = "tofu-mib2"
  included = ["1.3.6.1.2.1"]
  excluded = ["1.3.6.1.2.1.4"]
}

resource "fs3900_snmp_group" "monitoring" {
  name           = "tofu-monitoring"
  security_level = "priv"
  read_view      = fs3900_snmp_view.mib2.name
}

resource "fs3900_snmp_user" "nms" {
  name          = "tofu-nms"
  group         = fs3900_snmp_group.monitoring.name
  auth_protocol = "sha"
  auth_key      = "0123456789abcdef0123456789abcdef01234567"
  priv_protocol = "aes128"
  priv_key      = "89abcdef0123456789abcdef0123456789abcdef"
}

# MSTP settings exist only in MSTP mode (-var stp_mode=mstp); the switch
# discards them when it leaves that mode.
resource "fs3900_mst_configuration" "this" {
  count      = var.stp_mode == "mstp" ? 1 : 0
  region     = "tofu"
  revision   = 3
  depends_on = [fs3900_spanning_tree.this]
}

resource "fs3900_mst_instance" "one" {
  count       = var.stp_mode == "mstp" ? 1 : 0
  instance_id = 1
  vlans       = [100, fs3900_vlan.scratch.vlan_id]
  priority    = 4096
  depends_on  = [fs3900_spanning_tree.this]
}

# A port's cost and priority inside that instance.
resource "fs3900_mst_port" "extras_one" {
  count         = var.stp_mode == "mstp" ? 1 : 0
  port          = "1/13"
  instance_id   = fs3900_mst_instance.one[0].instance_id
  path_cost     = 5000
  port_priority = 64
}

resource "fs3900_static_mac" "printer" {
  mac       = "00-11-22-33-44-55"
  vlan_id   = 100
  interface = "1/8"
}

variable "mirror_sources" {
  type    = list(string)
  default = ["1/9"]
}

resource "fs3900_mirror_session" "debug" {
  session     = 1
  sources     = var.mirror_sources
  direction   = "rx"
  destination = "1/10"
}

# The switch's own address in the scratch VLAN, and a route through it. Both
# use documentation address ranges.
resource "fs3900_vlan_interface" "scratch" {
  vlan_id    = fs3900_vlan.scratch.vlan_id
  ip_address = "192.0.2.1"
  netmask    = "255.255.255.0"
}

resource "fs3900_vlan_interface_ipv6" "scratch" {
  vlan_id               = fs3900_vlan.scratch.vlan_id
  enabled               = true
  addresses             = ["2001:DB8:0:00FF:640:1000:AC1E:4/76"]
  router_advertisements = false
}

resource "fs3900_static_route" "lab" {
  destination = "198.51.100.0"
  netmask     = "255.255.255.0"
  gateway     = "192.0.2.2"

  depends_on = [fs3900_vlan_interface.scratch]
}

# Access lists. Rules are written the way the switch prints them.
variable "acl_rules" {
  type    = list(string)
  default = ["permit host 192.0.2.1", "deny 192.0.2.0 255.255.255.0", "permit any"]
}

resource "fs3900_acl" "admin" {
  name  = "tofu-admin"
  rules = var.acl_rules
}

resource "fs3900_acl" "ssh" {
  name  = "tofu-ssh"
  type  = "extended"
  rules = ["permit TCP any host 192.0.2.1 destination-port 22"]
}

# Access: a login account (password given as the hash the switch stores),
# client address ranges allowed to reach a management service, and the
# address of the out-of-band port.

variable "user_privilege" {
  type    = number
  default = 1
}

resource "fs3900_user" "operator" {
  name          = "tofu-operator"
  privilege     = var.user_privilege
  password_hash = "0123456789abcdef0123456789abcdef"
}

resource "fs3900_management_filter" "web" {
  service = "http"
  start   = "192.0.2.1"
  end     = "192.0.2.9"
}

# Every change to the telnet list ends the provider's own session; it
# reconnects.
resource "fs3900_management_filter" "telnet" {
  service = "telnet"
  start   = "192.0.2.1"
  end     = "192.0.2.1"
}

resource "fs3900_management_address" "oob" {
  address = "192.168.1.2"
  netmask = "255.255.255.0"
}

variable "qos_alt" {
  type    = bool
  default = false
}

# Which egress queue each internal priority uses, switch-wide.
resource "fs3900_qos_queue_map" "this" {
  queues = var.qos_alt ? [2, 0, 1, 3, 4, 5, 6, 7] : [2, 1, 1, 3, 4, 5, 6, 7]
}
