# Lines of the global configuration.
resource "fs3900_config_lines" "sntp_poll" {
  lines = ["sntp poll 64"]
}

# Lines inside one block.
resource "fs3900_config_lines" "port_9" {
  context = "interface ethernet 1/9"
  lines   = ["lldp tlv med civic-addr country US"]
}

# A line that is not removed with "no <line>" needs an undo entry.
resource "fs3900_config_lines" "igmp_priority" {
  lines = ["ip igmp snooping priority 3"]
  undo = {
    "ip igmp snooping priority 3" = "no ip igmp snooping priority"
  }
}
