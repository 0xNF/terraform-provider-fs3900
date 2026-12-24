# One queue per internal priority, 0 to 7.
resource "fs3900_qos_queue_map" "this" {
  queues = [2, 0, 1, 3, 4, 5, 6, 7]
}
