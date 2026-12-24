variable "trap_community" {
  type      = string
  sensitive = true
}

resource "fs3900_snmp_trap_target" "nms" {
  address   = "192.0.2.50"
  community = var.trap_community
  version   = "2c"
}
