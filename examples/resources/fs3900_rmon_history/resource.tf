resource "fs3900_rmon_history" "port_9" {
  port     = "1/9"
  index    = 60
  buckets  = 10
  interval = 60
}
