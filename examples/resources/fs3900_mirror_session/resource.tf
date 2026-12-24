resource "fs3900_mirror_session" "debug" {
  session     = 1
  sources     = ["1/9"]
  direction   = "rx"
  destination = "1/10"
}
