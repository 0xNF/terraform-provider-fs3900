resource "fs3900_static_route" "lab" {
  destination = "198.51.100.0"
  netmask     = "255.255.255.0"
  gateway     = "192.0.2.2"
}
