resource "fs3900_ip_source_binding" "host" {
  mac        = "00-11-22-aa-bb-55"
  ip_address = "192.0.2.9"
  vlan_id    = 200
  port       = "1/13"
}
