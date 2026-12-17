# Read-only starting point for the real switch: nothing here changes it.
#   export FS3900_HOST=203.0.113.4 FS3900_USERNAME=... FS3900_PASSWORD=...
#   TF_CLI_CONFIG_FILE=$PWD/examples/dev.tfrc tofu -chdir=examples/basic plan
terraform {
  required_providers {
    fs3900 = { source = "0xNF/fs3900" }
  }
}

provider "fs3900" {}

data "fs3900_running_config" "now" {}

output "vlan_ids" {
  value = data.fs3900_running_config.now.vlan_ids
}

output "interfaces" {
  value = data.fs3900_running_config.now.interfaces
}

# To bring existing objects under management, import them, then run plan and
# adjust the arguments until it reports no changes:
#
# import {
#   to = fs3900_vlan.mgmt
#   id = "100"
# }
# resource "fs3900_vlan" "mgmt" {
#   vlan_id = 100
#   name    = "Mgmt"
# }
#
# import {
#   to = fs3900_interface.firewall_mgmt
#   id = "1/1"
# }
# resource "fs3900_interface" "firewall_mgmt" {
#   name        = "1/1"
#   description = "firewall mgmt"
#   mode        = "access"
#   access_vlan = 100
# }
