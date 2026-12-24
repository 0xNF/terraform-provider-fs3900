resource "fs3900_snmp_view" "mib2" {
  name     = "mib2"
  included = ["1.3.6.1.2.1"]
  excluded = ["1.3.6.1.2.1.4"]
}
