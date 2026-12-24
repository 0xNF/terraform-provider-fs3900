resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

resource "fs3900_static_mac" "printer" {
  mac       = "00-11-22-aa-bb-55"
  vlan_id   = fs3900_vlan.servers.vlan_id
  interface = "1/5"
}
