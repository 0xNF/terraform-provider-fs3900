variable "monitoring_community" {
  type      = string
  sensitive = true
}

# Exactly one read-only community, and no read/write ones.
resource "fs3900_snmp_communities" "this" {
  read_only  = [var.monitoring_community]
  read_write = []
}
