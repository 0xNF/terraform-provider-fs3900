resource "fs3900_igmp_snooping_vlan" "servers" {
  vlan_id        = 200
  fast_leave     = true
  query_interval = 100
  static_groups  = ["239.1.1.1 interface ethernet 1/13"]
}
