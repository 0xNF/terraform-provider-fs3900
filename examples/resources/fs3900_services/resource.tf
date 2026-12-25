# SSH cannot be turned off here: the provider depends on it.
resource "fs3900_services" "this" {
  telnet = false
  http   = false
  https  = true
  snmp   = true
}
