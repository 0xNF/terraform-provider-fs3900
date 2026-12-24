resource "fs3900_mld_snooping_vlan" "servers" {
  vlan_id       = 200
  fast_leave    = true
  static_groups = ["ff05::1:3 interface ethernet 1/13"]
}
