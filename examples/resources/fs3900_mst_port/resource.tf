resource "fs3900_spanning_tree" "this" {
  mode = "mstp"
}

resource "fs3900_mst_instance" "one" {
  instance_id = 1
  vlans       = [100, 200]
  priority    = 4096
  depends_on  = [fs3900_spanning_tree.this]
}

resource "fs3900_mst_port" "uplink" {
  port          = "1/9"
  instance_id   = fs3900_mst_instance.one.instance_id
  path_cost     = 5000
  port_priority = 64
}
