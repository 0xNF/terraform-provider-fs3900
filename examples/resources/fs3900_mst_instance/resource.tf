resource "fs3900_spanning_tree" "this" {
  mode = "mstp"
}

resource "fs3900_mst_instance" "one" {
  instance_id = 1
  vlans       = [100, 200]
  priority    = 4096
  depends_on  = [fs3900_spanning_tree.this]
}
