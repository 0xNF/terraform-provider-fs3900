resource "fs3900_ipv6_source_binding" "host" {
  mac        = "00-11-22-aa-bb-55"
  ip_address = "2001:db8::9"
  vlan_id    = 200
  port       = "1/13"
}
