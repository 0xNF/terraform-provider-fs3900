resource "fs3900_utilization_alarm" "this" {
  cpu_rising  = 95
  cpu_falling = 85
}
