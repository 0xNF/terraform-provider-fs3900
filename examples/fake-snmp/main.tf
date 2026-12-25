# SNMP as a whole and login keys, for e2e_snmp.sh. Meant for the fake switch:
# it takes over every community. Kept apart from examples/fake because
# fs3900_snmp_communities and fs3900_snmp_community exclude each other.
terraform {
  required_providers {
    fs3900 = { source = "0xNF/fs3900" }
  }
}

provider "fs3900" {}

variable "agent" {
  type    = bool
  default = true
}

# null leaves that access level unmanaged.
variable "read_only" {
  type    = set(string)
  default = []
}

variable "read_write" {
  type    = set(string)
  default = []
}

variable "v3_password" {
  type      = string
  sensitive = true
  ephemeral = true
  default   = "correct-horse"
}

variable "v3_version" {
  type    = number
  default = 1
}

variable "v3_group" {
  type    = string
  default = "tofu-a"
}

variable "v3_cipher" {
  type    = string
  default = "aes128"
}

resource "fs3900_services" "this" {
  snmp = var.agent
}

resource "fs3900_snmp_communities" "this" {
  read_only  = var.read_only
  read_write = var.read_write
}

resource "fs3900_snmp_group" "group" {
  for_each       = toset(["tofu-a", "tofu-b"])
  name           = each.key
  security_level = "auth"
}

resource "fs3900_snmp_user" "nms" {
  name                = "tofu-nms"
  group               = fs3900_snmp_group.group[var.v3_group].name
  auth_protocol       = "sha"
  auth_password_wo    = var.v3_password
  priv_protocol       = var.v3_cipher
  priv_password_wo    = var.v3_cipher == "" ? null : var.v3_password
  password_wo_version = var.v3_version
}

data "fs3900_login_keys" "all" {}

output "login_keys" {
  value = { for k in data.fs3900_login_keys.all.keys : k.username => k.fingerprint... }
}
