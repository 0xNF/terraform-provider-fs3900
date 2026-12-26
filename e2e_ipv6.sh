#!/usr/bin/env bash
# End-to-end run of fs3900_vlan_interface_ipv6 with a real tofu binary
# against the fake switch. Touches no hardware. Can run beside the other two.
set -euo pipefail
cd "$(dirname "$0")"

work=$(mktemp -d)
fake=
trap 'kill $fake 2>/dev/null || true; rm -rf "$work"' EXIT
mkdir "$work/bin" "$work/imp"
go build -o "$work/bin/terraform-provider-fs3900" .
go build -o "$work/fakeswitch" ./libfs3900/cmd/fakeswitch
go build -o "$work/fs3900cli" ./libfs3900/cmd/fs3900cli
go build -o "$work/fs3900hcl" ./cmd/fs3900hcl
printf 'provider_installation {\n  dev_overrides { "0xNF/fs3900" = "%s" }\n  direct {}\n}\n' "$work/bin" > "$work/dev.tfrc"
header='terraform {
  required_providers {
    fs3900 = { source = "0xNF/fs3900" }
  }
}
provider "fs3900" {}
'
printf '%s' "$header" > "$work/main.tf"
cat >> "$work/main.tf" <<'HCL'
variable "ipv4" {
  type    = bool
  default = true
}
variable "ipv6" {
  type    = bool
  default = true
}
variable "enabled" {
  type    = bool
  default = true
}
variable "addresses" {
  type    = set(string)
  default = ["2001:DB8:0:00FF:640:1000:AC1E:4/76"]
}
resource "fs3900_vlan" "scratch" {
  vlan_id = 2000
  name    = "Scratch"
}
resource "fs3900_vlan_interface" "scratch" {
  count      = var.ipv4 ? 1 : 0
  vlan_id    = fs3900_vlan.scratch.vlan_id
  ip_address = "192.0.2.1"
  netmask    = "255.255.255.0"
}
resource "fs3900_vlan_interface_ipv6" "scratch" {
  count                 = var.ipv6 ? 1 : 0
  vlan_id               = fs3900_vlan.scratch.vlan_id
  enabled               = var.enabled
  addresses             = var.addresses
  router_advertisements = false
}
HCL

"$work/fakeswitch" -listen 127.0.0.1:0 -config libfs3900/cli/testdata/startup.cfg > "$work/fake.log" &
fake=$!
for _ in $(seq 50); do grep -q FS3900_HOST_KEY "$work/fake.log" && break; sleep 0.1; done
eval "$(grep '^export' "$work/fake.log")"
export TF_CLI_CONFIG_FILE="$work/dev.tfrc"
unset SSH_AUTH_SOCK

tofu() { command tofu -chdir="$work" "$@" -no-color; }
step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAIL: $*"; exit 1; }
expect_plan() { local want=$1; shift; local rc=0; tofu plan -detailed-exitcode "$@" >"$work/plan.out" 2>&1 || rc=$?
  [ "$rc" = "$want" ] || { cat "$work/plan.out"; fail "plan exit $rc, want $want"; }; }
refused() { local want=$1; shift; if tofu "$@" >"$work/err.out" 2>&1; then fail "accepted: $*"; fi
  grep -q "$want" "$work/err.out" || { cat "$work/err.out"; fail "wrong error, want: $want"; }; }
svi() { "$work/fs3900cli" show running-config | sed -n '/^interface vlan 2000/,/^!/p'; }

step "apply; the second plan is empty, also with another spelling"
tofu apply -auto-approve | grep -E '^Apply'
svi
expect_plan 0
expect_plan 0 -var 'addresses=["2001:db8:0:ff:640:1000:ac1e:4/76"]'

step "an address added by hand shows in the plan and is removed"
"$work/fs3900cli" -configure "interface vlan 2000" "ipv6 address 2001:db8:1::9/64"
expect_plan 2
grep -q '2001:db8:1::9/64' "$work/plan.out" || { cat "$work/plan.out"; fail "not in the plan"; }
tofu apply -auto-approve | grep -E '^Apply'
svi | grep -q '2001:db8:1::9' && fail "still there"

step "another address in the same subnet; import"
tofu apply -auto-approve -var 'addresses=["2001:db8:0:ff:640:1000:ac1e:5/76"]' | grep -E '^Apply'
expect_plan 0 -var 'addresses=["2001:db8:0:ff:640:1000:ac1e:5/76"]'
{ printf '%s' "$header"; "$work/fs3900hcl"; } > "$work/imp/main.tf"
command tofu -chdir="$work/imp" plan -no-color > "$work/imp.out" 2>&1 || { cat "$work/imp.out"; fail "import plan"; }
grep -q '# fs3900_vlan_interface_ipv6.vlan_2000 will be imported' "$work/imp.out" || fail "not imported"
grep -E '^Plan: [0-9]+ to import, 0 to add, 0 to change, 0 to destroy' "$work/imp.out" || { cat "$work/imp.out"; fail "import plan has changes"; }

step "no addresses, then off as well"
tofu apply -auto-approve -var 'addresses=[]' | grep -E '^Apply'
tofu apply -auto-approve -var 'addresses=[]' -var enabled=false | grep -E '^Apply'
expect_plan 0 -var 'addresses=[]' -var enabled=false
svi | grep -q 'ipv6 enable' && fail "still enabled"

step "refused at plan time"
refused 'overlap' plan -var 'addresses=["2001:db8::1/64","2001:db8::2/64"]'
refused 'link-local' plan -var 'addresses=["fe80::1/64"]'
refused 'cannot be off' plan -var enabled=false

step "either address goes without the other; the last one takes the interface along"
tofu apply -auto-approve | grep -E '^Apply'
tofu apply -auto-approve -var ipv4=false | grep -E '^Apply'
svi | grep -q '^ ipv6 address 2001:db8:0:ff:640:1000:ac1e:4/76' || fail "the IPv6 address went with the IPv4 one"
expect_plan 0 -var ipv4=false
tofu apply -auto-approve -var ipv6=false | grep -E '^Apply'
svi | grep -q '^ ip address 192.0.2.1' || fail "the IPv4 address went with the IPv6 one"
svi | grep -q 'ipv6' && fail "IPv6 lines left"
tofu apply -auto-approve | grep -E '^Apply'
tofu destroy -auto-approve | grep -E '^Destroy'
[ -z "$(svi)" ] || fail "VLAN interface left behind"
echo "OK"
