data "fs3900_running_config" "now" {}

output "vlan_ids" {
  value = data.fs3900_running_config.now.vlan_ids
}
