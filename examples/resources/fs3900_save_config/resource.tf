resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

# Saves again whenever one of the listed resources changes.
resource "fs3900_save_config" "this" {
  triggers = {
    servers = jsonencode(fs3900_vlan.servers)
  }
}
