resource "fs3900_rmon_event" "log" {
  index       = 5
  log         = true
  description = "threshold-crossed"
}
