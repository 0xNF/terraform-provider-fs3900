# Only these addresses can reach the web UI afterwards.
resource "fs3900_management_filter" "web" {
  service = "http"
  start   = "192.0.2.1"
  end     = "192.0.2.9"
}
