#!/usr/bin/env bash
# End-to-end run of examples/fake with a real tofu binary against the fake
# switch seeded with the saved config of the real one. Touches no hardware.
# Runs its three parts side by side, each against its own fake switch;
# `e2e_fake.sh 1`, `2` or `3` runs one of them.
set -euo pipefail
cd "$(dirname "$0")"

work=$(mktemp -d)
part=${1:-}
if [ -z "$part" ]; then
  trap 'rm -rf "$work"' EXIT
  "$0" 1 > "$work/1.log" 2>&1 & one=$!
  "$0" 2 > "$work/2.log" 2>&1 & two=$!
  "$0" 3 > "$work/3.log" 2>&1 & three=$!
  rc=0
  wait $one || rc=1
  wait $two || rc=1
  wait $three || rc=1
  cat "$work/1.log" "$work/2.log" "$work/3.log"
  [ $rc = 0 ] || echo "FAIL: see above"
  exit $rc
fi
fake=
trap 'kill $fake 2>/dev/null || true; rm -rf "$work"' EXIT

mkdir "$work/bin"
go build -o "$work/bin/terraform-provider-fs3900" .
go build -o "$work/fakeswitch" ./libfs3900/cmd/fakeswitch
go build -o "$work/fs3900cli" ./libfs3900/cmd/fs3900cli
go build -o "$work/fs3900hcl" ./cmd/fs3900hcl
cp examples/fake/main.tf "$work/"
printf 'provider_installation {\n  dev_overrides { "0xNF/fs3900" = "%s" }\n  direct {}\n}\n' "$work/bin" > "$work/dev.tfrc"

"$work/fakeswitch" -listen 127.0.0.1:0 -pager 24 \
  -config "${FS3900_SEED_CONFIG:-libfs3900/cli/testdata/startup.cfg}" > "$work/fake.log" &
fake=$!
for _ in $(seq 50); do grep -q FS3900_HOST_KEY "$work/fake.log" && break; sleep 0.1; done
eval "$(grep '^export' "$work/fake.log")"
export TF_CLI_CONFIG_FILE="$work/dev.tfrc"
unset SSH_AUTH_SOCK

tofu() { command tofu -chdir="$work" "$@" -no-color; }
step() { printf '\n=== %s\n' "$*"; }
# With -detailed-exitcode plan exits 0 for "no changes" and 2 for a diff.
expect_plan() { local want=$1; shift; local rc=0; tofu plan -detailed-exitcode "$@" >"$work/plan.out" || rc=$?
  [ "$rc" = "$want" ] || { cat "$work/plan.out"; echo "FAIL: plan exit $rc, want $want"; exit 1; }; }

step "apply"
tofu apply -auto-approve | tail -n 8
step "second plan is empty"
expect_plan 0

if [ "$part" = 1 ]; then
step "update: rename VLAN, change trunk set"
tofu apply -auto-approve -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]' | grep -E '^(Apply|  [~+-])|will be|must be' || true
expect_plan 0 -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]'

step "trunk: allow-all off, exact list instead"
tofu apply -auto-approve -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]' -var trunk_all=false | grep -E '^Apply'
expect_plan 0 -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]' -var trunk_all=false
tofu apply -auto-approve -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]' | grep -E '^Apply'

step "link aggregation: group settings land on the members; drop a member"
"$work/fs3900cli" show running-config | grep -A8 -E '^interface ethernet 1/1[12]$' | grep -E 'interface|channel-group|trunk|description'
"$work/fs3900cli" show running-config | grep -c 'channel-group 6 mode on' | grep -qx 2 || { echo "FAIL: expected two LAG members"; exit 1; }
tofu apply -auto-approve -var 'lag_members=["1/11"]' | grep -E '^Apply'
expect_plan 0 -var 'lag_members=["1/11"]'
"$work/fs3900cli" show running-config | grep -c 'channel-group 6 mode on' | grep -qx 1 || { echo "FAIL: expected one LAG member"; exit 1; }
tofu apply -auto-approve | grep -E '^Apply'

step "access list: insert a rule in the middle"
tofu apply -auto-approve -var 'acl_rules=["permit host 192.0.2.1","permit host 192.0.2.7","deny 192.0.2.0 255.255.255.0","permit any"]' | grep -E '^Apply'
expect_plan 0 -var 'acl_rules=["permit host 192.0.2.1","permit host 192.0.2.7","deny 192.0.2.0 255.255.255.0","permit any"]'
"$work/fs3900cli" show running-config | grep -A5 '^IP access-list tofu-admin'
tofu apply -auto-approve | grep -E '^Apply'

step "mirror session: add a source"
tofu apply -auto-approve -var 'mirror_sources=["1/9","1/3"]' | grep -E '^Apply'
expect_plan 0 -var 'mirror_sources=["1/9","1/3"]'
tofu apply -auto-approve | grep -E '^Apply'

step "spanning tree: to MSTP and back; leaving MSTP makes the switch ask, the provider answers"
tofu apply -auto-approve -var stp_mode=mstp | grep -E '^Apply'
"$work/fs3900cli" show running-config | grep -q '^spanning-tree mode mstp' || { echo "FAIL: not in MSTP mode"; exit 1; }
expect_plan 0 -var stp_mode=mstp
"$work/fs3900cli" show running-config | grep -A4 '^spanning-tree mst configuration'
"$work/fs3900cli" show running-config | grep -c 'spanning-tree instance 1 \(path-cost 5000\|port-priority 64\)' | grep -qx 2 || { echo "FAIL: per-port MSTP instance settings missing"; exit 1; }
# Import in MSTP mode: the generated HCL must cover the MSTP resources and the
# per-VLAN IGMP options, and plan with nothing to change.
mkdir "$work/impm"
{ printf 'terraform {\n  required_providers {\n    fs3900 = { source = "0xNF/fs3900" }\n  }\n}\nprovider "fs3900" {}\n\n'
  "$work/fs3900hcl"; } > "$work/impm/main.tf"
command tofu -chdir="$work/impm" plan -no-color > "$work/impm.out" 2>&1 || { cat "$work/impm.out"; echo "FAIL: MSTP import plan"; exit 1; }
grep -E '^Plan:' "$work/impm.out"
grep -qE "^Plan: [0-9]+ to import, 0 to add, 0 to change, 0 to destroy" "$work/impm.out" || { grep -B3 -A25 "will be updated" "$work/impm.out"; echo "FAIL: MSTP import plan has changes"; exit 1; }
for r in fs3900_mst_port.port_1_13_1 fs3900_igmp_snooping_vlan.vlan_2000 fs3900_mst_instance.instance_1 \
  fs3900_mld_snooping_vlan.vlan_2000 fs3900_ip_source_binding.binding_1 fs3900_voice_vlan.this fs3900_arp_inspection.this \
  fs3900_acl.acl_arp_tofu_arp fs3900_ipv6_source_binding.binding_1 fs3900_qos_queue_map.this fs3900_rmon_alarm.alarm_30 fs3900_rmon_history.history_1_13_60 fs3900_rmon_statistics.stats_1_13_30 fs3900_cpu_guard.this fs3900_dos_protection.this; do
  grep -q "# $r will be imported" "$work/impm.out" || { echo "FAIL: $r not imported"; exit 1; }
done
tofu apply -auto-approve | grep -E '^Apply'
"$work/fs3900cli" show running-config | grep -q '^spanning-tree mode' && { echo "FAIL: still not RSTP"; exit 1; }

echo "OK (part 1)"
exit
fi

if [ "$part" = 2 ]; then
step "IGMP snooping per VLAN: change a number; the switch-wide querier stays off"
"$work/fs3900cli" show running-config | grep 'igmp'
tofu apply -auto-approve -var igmp_query_interval=125 | grep -E '^Apply'
expect_plan 0 -var igmp_query_interval=125
"$work/fs3900cli" show running-config | grep -q 'query-interval' && { echo "FAIL: default query interval still printed"; exit 1; }
"$work/fs3900cli" show running-config | grep -q '^no ip igmp snooping querier' || { echo "FAIL: querier not off"; exit 1; }
tofu apply -auto-approve | grep -E '^Apply'

step "ARP inspection: drop two checks (they only go all together); per-port rate back to default"
"$work/fs3900cli" show running-config | grep -E 'arp inspection|ip source|voice vlan|mld|queue|qos|priority default'
tofu apply -auto-approve -var 'arp_checks=["ip"]' -var arp_rate=15 -var arp_static=true -var arp_log_interval=30 | grep -E '^Apply'
expect_plan 0 -var 'arp_checks=["ip"]' -var arp_rate=15 -var arp_static=true -var arp_log_interval=30
"$work/fs3900cli" show running-config | grep -q '^ip arp inspection filter tofu-arp vlan 2000 static' || { echo "FAIL: filter not static"; exit 1; }
"$work/fs3900cli" show running-config | grep -q '^ip arp inspection log-buffer logs 5 interval 30' || { echo "FAIL: log buffer not changed"; exit 1; }
"$work/fs3900cli" show running-config | grep -c 'ip arp inspection validate' | grep -qx 1 || { echo "FAIL: expected one validate line"; exit 1; }
"$work/fs3900cli" show running-config | grep -q 'ip arp inspection limit' && { echo "FAIL: default ARP rate still printed"; exit 1; }
tofu apply -auto-approve | grep -E '^Apply'

step "CPU guard: lower both watermarks past each other's old value; RMON alarm replaced in place"
"$work/fs3900cli" show running-config | grep -E '^cpu|^memory|dos-protection|rmon'
tofu apply -auto-approve -var cpu_high=60 -var cpu_low=40 -var rmon_rising=200 | grep -E '^Apply'
expect_plan 0 -var cpu_high=60 -var cpu_low=40 -var rmon_rising=200
"$work/fs3900cli" show running-config | grep -q '^cpu guard high-watermark 60' || { echo "FAIL: watermark not changed"; exit 1; }
"$work/fs3900cli" show running-config | grep -q 'rising-threshold 200 5 ' || { echo "FAIL: alarm not changed"; exit 1; }
tofu apply -auto-approve | grep -E '^Apply'

echo "OK (part 2)"
exit
fi

step "QoS maps: entries moved to another value, table and queue map back to their defaults"
"$work/fs3900cli" show running-config | grep -E 'qos map'
"$work/fs3900cli" show running-config | grep -q '^ qos map phb-queue 1 from 1$' || { echo "FAIL: queue map not set"; exit 1; }
tofu apply -auto-approve -var qos_alt=true | grep -E '^Apply'
expect_plan 0 -var qos_alt=true
"$work/fs3900cli" show running-config | grep -q 'qos map dscp-mutation 6 0 from 12' || { echo "FAIL: DSCP entry not moved"; exit 1; }
"$work/fs3900cli" show running-config | grep -q 'phb-queue\|ip-prec-dscp' && { echo "FAIL: default maps still printed"; exit 1; }
tofu apply -auto-approve | grep -E '^Apply'

step "access: user, client filters (the telnet one drops the session), out-of-band address"
"$work/fs3900cli" show running-config | grep -E '^username tofu|^management'
tofu apply -auto-approve -var user_privilege=8 | grep -E '^Apply'
expect_plan 0 -var user_privilege=8
"$work/fs3900cli" show running-config | grep -q '^username tofu-operator privilege 8' || { echo "FAIL: privilege not changed"; exit 1; }
tofu apply -auto-approve | grep -E '^Apply'

step "time servers: drop one, add another"
tofu apply -auto-approve -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]' -var 'ntp_servers=["192.0.2.2","192.0.2.3"]' | grep -E '^Apply'
expect_plan 0 -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]' -var 'ntp_servers=["192.0.2.2","192.0.2.3"]'
"$work/fs3900cli" show running-config | grep -E '^hostname|^ntp|^sntp|^dns|^clock|^logging|service|ssh|community|system-location|capabilities|flowcontrol|rate-limit|speed-duplex|storm|port-traps|lldp tlv|spanning|port security|loopback|igmp|dhcp|mac-address|monitor|ip route|ip address'
"$work/fs3900cli" show running-config | grep -q 'ntp server 192.0.2.1' && { echo "FAIL: dropped line still present"; exit 1; }
tofu apply -auto-approve -var scratch_name=Renamed -var 'trunk_vlans=[1016,1033]' | grep -E '^Apply'

step "generated HCL imports the whole switch with nothing to change"
mkdir "$work/imp"
{ printf 'terraform {\n  required_providers {\n    fs3900 = { source = "0xNF/fs3900" }\n  }\n}\nprovider "fs3900" {}\n\n'
  "$work/fs3900hcl"; } > "$work/imp/main.tf"
command tofu -chdir="$work/imp" plan -no-color > "$work/imp.out" 2>&1 || { cat "$work/imp.out"; echo "FAIL: import plan"; exit 1; }
grep -E '^Plan:' "$work/imp.out"
grep -qE "^Plan: [0-9]+ to import, 0 to add, 0 to change, 0 to destroy" "$work/imp.out" || { grep -B3 -A25 "will be updated" "$work/imp.out"; echo "FAIL: import plan has changes"; exit 1; }
command tofu -chdir="$work/imp" apply -auto-approve -no-color | grep -E '^Apply'
command tofu -chdir="$work/imp" plan -no-color -detailed-exitcode > /dev/null || { echo "FAIL: plan after import not empty"; exit 1; }

step "the address the provider connects to and the default route cannot be changed or removed"
# The fake is reached at 127.0.0.1, so give VLAN 100 that address.
"$work/fs3900cli" -configure "interface vlan 100" "ip address 127.0.0.1 255.0.0.0"
"$work/fs3900cli" -global "ip route 0.0.0.0 0.0.0.0 203.0.113.1"
mkdir "$work/guard"
cat > "$work/guard/main.tf" <<'HCL'
terraform {
  required_providers {
    fs3900 = { source = "0xNF/fs3900" }
  }
}
provider "fs3900" {}
variable "addr" {
  type    = string
  default = "127.0.0.1"
}
import {
  to = fs3900_vlan_interface.mgmt
  id = "100"
}
resource "fs3900_vlan_interface" "mgmt" {
  vlan_id    = 100
  ip_address = var.addr
  netmask    = "255.0.0.0"
}
import {
  to = fs3900_static_route.default
  id = "0.0.0.0/0.0.0.0/203.0.113.1"
}
resource "fs3900_static_route" "default" {
  destination = "0.0.0.0"
  netmask     = "0.0.0.0"
  gateway     = "203.0.113.1"
}
HCL
guard() { command tofu -chdir="$work/guard" "$@" -no-color; }
guard apply -auto-approve | grep -E '^Apply'
if guard apply -auto-approve -var addr=127.0.0.2 >"$work/err.out" 2>&1; then
  cat "$work/err.out"; echo "FAIL: changing the management address should have failed"; exit 1
fi
grep -q 'Refusing to change the management address' "$work/err.out" || { cat "$work/err.out"; echo "FAIL: wrong error"; exit 1; }
if guard destroy -auto-approve >"$work/err.out" 2>&1; then
  cat "$work/err.out"; echo "FAIL: destroy should have failed"; exit 1
fi
grep -E '^Error' "$work/err.out"
grep -q 'Refusing to change the management address' "$work/err.out" || { echo "FAIL: management address not guarded"; exit 1; }
grep -q 'Refusing to remove the default route' "$work/err.out" || { echo "FAIL: default route not guarded"; exit 1; }
"$work/fs3900cli" show running-config > "$work/rc.out"
grep -q '^ ip address 127.0.0.1 255.0.0.0' "$work/rc.out" || { echo "FAIL: management address changed"; exit 1; }
grep -q '^ip route 0.0.0.0 0.0.0.0 203.0.113.1' "$work/rc.out" || { echo "FAIL: default route removed"; exit 1; }

step "referencing a VLAN that does not exist is refused before touching the switch"
if tofu apply -auto-approve -var scratch_name=Renamed -var 'trunk_vlans=[1016,3000]' >"$work/err.out" 2>&1; then
  cat "$work/err.out"; echo "FAIL: apply should have failed"; exit 1
fi
grep -A3 'Error:' "$work/err.out"
grep -q 'VLAN does not exist' "$work/err.out" || { echo "FAIL: wrong error"; exit 1; }

step "a VLAN still used by ports cannot be destroyed"
if tofu destroy -auto-approve -var scratch_name=Renamed >"$work/err.out" 2>&1; then
  cat "$work/err.out"; echo "FAIL: destroy should have failed"; exit 1
fi
grep -A2 'VLAN is still in use' "$work/err.out" || { cat "$work/err.out"; echo "FAIL: wrong error"; exit 1; }

step "detach ports, then destroy"
tofu apply -auto-approve -var scratch_name=Renamed -var attach=false -var 'trunk_vlans=[1016]' | tail -n 4 | head -n 1
tofu destroy -auto-approve -var scratch_name=Renamed -var attach=false -var 'trunk_vlans=[1016]' | tail -n 3

kill -INT $fake; wait $fake 2>/dev/null || true
step "fake switch afterwards"
grep -E '^ VLAN 2000|^Startup' "$work/fake.log" && { echo "FAIL: VLAN 2000 still present"; exit 1; }
grep -E '^ ipv6 (enable|address|nd)|^interface vlan 2000' "$work/fake.log" && { echo "FAIL: VLAN interface not removed on destroy"; exit 1; }
grep -E '^sntp poll|capabilities symmetric' "$work/fake.log" && { echo "FAIL: config lines not removed on destroy"; exit 1; }
awk '/^interface ethernet 1\/(5|6|7|8)$/,/^!/' "$work/fake.log"
echo "OK (part 3)"
