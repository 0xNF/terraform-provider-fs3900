# Trust the port towards the DHCP server first.
resource "fs3900_interface" "uplink" {
  name                = "1/9"
  dhcp_snooping_trust = true
}

resource "fs3900_dhcp_snooping" "this" {
  enabled    = true
  vlans      = [200]
  depends_on = [fs3900_interface.uplink]
}
