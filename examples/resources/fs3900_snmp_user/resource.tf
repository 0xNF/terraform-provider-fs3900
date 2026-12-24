# Keys as the switch prints them after `encrypted`, not passwords.
variable "nms_auth_key" {
  type      = string
  sensitive = true
}

variable "nms_priv_key" {
  type      = string
  sensitive = true
}

resource "fs3900_snmp_group" "monitoring" {
  name           = "monitoring"
  security_level = "priv"
}

resource "fs3900_snmp_user" "nms" {
  name          = "nms"
  group         = fs3900_snmp_group.monitoring.name
  auth_protocol = "sha"
  auth_key      = var.nms_auth_key
  priv_protocol = "aes128"
  priv_key      = var.nms_priv_key
}
