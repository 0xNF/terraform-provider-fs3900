resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

resource "fs3900_acl" "static_hosts" {
  name  = "static-hosts"
  type  = "arp"
  rules = ["permit ip host 192.0.2.9 any mac host 00-11-22-aa-bb-55 any"]
}

resource "fs3900_arp_inspection" "this" {
  enabled  = true
  vlans    = [fs3900_vlan.servers.vlan_id]
  validate = ["src-mac", "ip"]
  filters  = ["${fs3900_acl.static_hosts.name} vlan ${fs3900_vlan.servers.vlan_id}"]
}
