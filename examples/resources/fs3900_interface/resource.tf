resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

resource "fs3900_vlan" "phones" {
  vlan_id = 300
  name    = "Phones"
}

# An access port.
resource "fs3900_interface" "printer" {
  name        = "1/5"
  description = "printer"
  mode        = "access"
  access_vlan = fs3900_vlan.servers.vlan_id
}

# A trunk: VLAN 100 untagged, 200 and 300 tagged. The native VLAN is not
# listed in trunk_allowed_vlans.
resource "fs3900_interface" "access_point" {
  name                = "1/6"
  description         = "access point"
  mode                = "trunk"
  native_vlan         = 100
  trunk_allowed_vlans = [fs3900_vlan.servers.vlan_id, fs3900_vlan.phones.vlan_id]
}

# A hybrid port: one PVID plus explicit tagged and untagged memberships.
resource "fs3900_interface" "phone" {
  name                  = "1/7"
  mode                  = "hybrid"
  native_vlan           = fs3900_vlan.servers.vlan_id
  hybrid_untagged_vlans = [fs3900_vlan.servers.vlan_id]
  hybrid_tagged_vlans   = [fs3900_vlan.phones.vlan_id]
  stp_edge_port         = "on"
  stp_bpdu_guard        = true
}
