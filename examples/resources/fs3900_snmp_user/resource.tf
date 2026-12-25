# Sent to the switch once, not kept in the state. Change the version together
# with a password.
variable "nms_auth_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

variable "nms_priv_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "fs3900_snmp_group" "monitoring" {
  name           = "monitoring"
  security_level = "priv"
}

resource "fs3900_snmp_user" "nms" {
  name                = "nms"
  group               = fs3900_snmp_group.monitoring.name
  auth_protocol       = "sha"
  auth_password_wo    = var.nms_auth_password
  priv_protocol       = "aes128"
  priv_password_wo    = var.nms_priv_password
  password_wo_version = 1
}
