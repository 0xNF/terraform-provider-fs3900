resource "fs3900_mld_snooping" "this" {
  enabled    = true
  querier    = true
  robustness = 3
}
