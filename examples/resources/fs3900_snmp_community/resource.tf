variable "snmp_community" {
  type      = string
  sensitive = true
}

resource "fs3900_snmp_community" "monitoring" {
  community = var.snmp_community
  access    = "ro"
}
