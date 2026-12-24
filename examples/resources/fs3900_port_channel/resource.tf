resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

resource "fs3900_port_channel" "nas" {
  channel_id = 6
  mode       = "static"
  members    = ["1/11", "1/12"]
}

# VLAN settings of the group; the switch copies them to the members.
resource "fs3900_interface" "nas" {
  name                = "port-channel ${fs3900_port_channel.nas.channel_id}"
  mode                = "trunk"
  native_vlan         = 100
  trunk_allowed_vlans = [fs3900_vlan.servers.vlan_id]
}
