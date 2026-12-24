resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

resource "fs3900_vlan_interface" "servers" {
  vlan_id    = fs3900_vlan.servers.vlan_id
  ip_address = "192.0.2.1"
  netmask    = "255.255.255.0"
}
