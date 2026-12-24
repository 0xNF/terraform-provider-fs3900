resource "fs3900_cpu_guard" "this" {
  enabled        = true
  high_watermark = 80
  low_watermark  = 65
  trap           = true
}
