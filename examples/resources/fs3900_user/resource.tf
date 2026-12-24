# The MD5 hash the switch stores: printf %s 'password' | md5sum
variable "operator_password_hash" {
  type      = string
  sensitive = true
}

resource "fs3900_user" "operator" {
  name          = "operator"
  privilege     = 1
  password_hash = var.operator_password_hash
}
