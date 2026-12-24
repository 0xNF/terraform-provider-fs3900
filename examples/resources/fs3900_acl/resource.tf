# Standard list: matches on the source address. Rules are written the way
# the switch prints them.
resource "fs3900_acl" "admin" {
  name  = "admin"
  rules = ["permit host 192.0.2.1", "deny 192.0.2.0 255.255.255.0", "permit any"]
}

resource "fs3900_acl" "ssh" {
  name  = "ssh"
  type  = "extended"
  rules = ["permit TCP any host 192.0.2.1 destination-port 22"]
}

resource "fs3900_acl" "one_host" {
  name  = "one-host"
  type  = "mac"
  rules = ["permit host 00-11-22-aa-bb-55 any", "deny any any"]
}

# Lists are bound to a port on fs3900_interface.
resource "fs3900_interface" "desk" {
  name       = "1/5"
  mac_acl_in = fs3900_acl.one_host.name
}
