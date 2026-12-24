resource "fs3900_dos_protection" "this" {
  land             = true
  tcp_null_scan    = true
  tcp_syn_fin_scan = true
  tcp_xmas_scan    = true
}
