resource "fs3900_spanning_tree" "this" {
  mode = "mstp"
}

resource "fs3900_mst_configuration" "this" {
  region     = "office"
  revision   = 1
  depends_on = [fs3900_spanning_tree.this]
}
