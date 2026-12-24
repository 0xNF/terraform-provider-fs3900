resource "fs3900_time" "this" {
  ntp_enabled = true
  ntp_servers = ["192.0.2.1", "192.0.2.2"]
}
