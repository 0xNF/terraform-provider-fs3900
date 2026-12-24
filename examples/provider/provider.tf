terraform {
  required_providers {
    fs3900 = {
      source = "0xNF/fs3900"
    }
  }
}

# The password comes from FS3900_PASSWORD, or use a key.
provider "fs3900" {
  host             = "192.0.2.10"
  username         = "admin"
  private_key_file = pathexpand("~/.ssh/switch_key")
}

resource "fs3900_vlan" "servers" {
  vlan_id = 200
  name    = "Servers"
}

resource "fs3900_interface" "server_1" {
  name        = "1/5"
  description = "server 1"
  mode        = "access"
  access_vlan = fs3900_vlan.servers.vlan_id
}
