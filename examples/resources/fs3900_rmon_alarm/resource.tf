resource "fs3900_rmon_event" "log" {
  index = 5
  log   = true
}

# Octets received on port 1/13, sampled every 30 seconds.
resource "fs3900_rmon_alarm" "in_octets" {
  index             = 30
  variable          = "1.3.6.1.2.1.2.2.1.10.13"
  interval          = 30
  rising_threshold  = 1000000
  rising_event      = fs3900_rmon_event.log.index
  falling_threshold = 10000
}
