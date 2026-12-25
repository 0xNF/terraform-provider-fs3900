data "fs3900_login_keys" "all" {}

variable "admin_key_fingerprint" {
  type        = string
  description = "As printed by ssh-keygen -lf key.pub, SHA256:..."
}

# Warns in every plan while any other key is accepted, or this one is missing.
check "login_keys" {
  assert {
    condition     = toset(data.fs3900_login_keys.all.keys[*].fingerprint) == toset([var.admin_key_fingerprint])
    error_message = "The switch does not accept exactly the expected login key."
  }
}
