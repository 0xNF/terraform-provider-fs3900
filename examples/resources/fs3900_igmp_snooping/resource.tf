resource "fs3900_igmp_snooping" "this" {
  enabled = true
  version = 3
  vlans   = [200]

  # The switch answers IGMP queries itself unless told not to.
  querier = false
}
