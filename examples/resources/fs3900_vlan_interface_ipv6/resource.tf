resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

resource "fs3900_vlan_interface_ipv6" "servers" {
  vlan_id               = fs3900_vlan.servers.vlan_id
  addresses             = ["2001:db8::4/64"]
  router_advertisements = false
}
