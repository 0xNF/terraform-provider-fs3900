resource "fs3900_loopback_detection" "this" {
  enabled           = true
  recovery_interval = 120
}

# Ports take part one by one.
resource "fs3900_interface" "desk" {
  name               = "1/5"
  loopback_detection = true
}
