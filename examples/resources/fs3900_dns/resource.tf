resource "fs3900_dns" "this" {
  lookup  = true
  servers = ["192.0.2.53"]
  domain  = "example.net"
}
