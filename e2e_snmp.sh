#!/usr/bin/env bash
# End-to-end run of examples/fake-snmp with a real tofu binary against the
# fake switch: the full set of communities, the SNMP agent, a v3 user from a
# password, login keys. Touches no hardware; can run beside e2e_fake.sh.
set -euo pipefail
cd "$(dirname "$0")"

work=$(mktemp -d)
trap 'kill $fake 2>/dev/null || true; rm -rf "$work"' EXIT
fake=

mkdir "$work/bin" "$work/tf"
go build -o "$work/bin/terraform-provider-fs3900" .
go build -o "$work/fakeswitch" ./libfs3900/cmd/fakeswitch
go build -o "$work/fs3900cli" ./libfs3900/cmd/fs3900cli
cp examples/fake-snmp/main.tf "$work/tf/"
printf 'provider_installation {\n  dev_overrides { "0xNF/fs3900" = "%s" }\n  direct {}\n}\n' "$work/bin" > "$work/dev.tfrc"
ssh-keygen -q -t rsa -b 4096 -N '' -C 'fake admin@example.org' -f "$work/key"

"$work/fakeswitch" -listen 127.0.0.1:0 -login-key "$(cat "$work/key.pub")" > "$work/fake.log" &
fake=$!
for _ in $(seq 50); do grep -q FS3900_HOST_KEY "$work/fake.log" && break; sleep 0.1; done
eval "$(grep '^export' "$work/fake.log")"
export TF_CLI_CONFIG_FILE="$work/dev.tfrc"
unset SSH_AUTH_SOCK

fail() { echo "FAIL: $*"; exit 1; }
step() { printf '\n=== %s\n' "$*"; }
tofu() { command tofu -chdir="$work/tf" "$@" -no-color; }
sw() { "$work/fs3900cli" -global "$@"; }
rc() { "$work/fs3900cli" show running-config > "$work/rc"; }
has() { grep -qE "$1" "$work/rc" || { grep snmp "$work/rc"; fail "config lacks $1"; }; }
hasnt() { ! grep -qE "$1" "$work/rc" || { grep snmp "$work/rc"; fail "config has $1"; }; }
# apply, then the next plan must be empty
apply() { tofu apply -auto-approve "$@" > "$work/out" 2>&1 || { cat "$work/out"; fail "apply $*"; }
  grep -E '^Apply' "$work/out"; plan 0 "$@"; rc; }
plan() { local want=$1 got=0; shift; tofu plan -detailed-exitcode "$@" > "$work/plan" 2>&1 || got=$?
  [ "$got" = "$want" ] || { cat "$work/plan"; fail "plan exit $got, want $want"; }; }

sw "ip ssh server enable" # the empty fake lacks it; fs3900_services guards it
step "communities nobody declared are removed, and the plan says how many"
sw "snmp-server community SeCr3t-ro ro" "snmp-server community SeCr3t-rw rw"
apply
hasnt 'snmp-server community'
sw "snmp-server community SeCr3t-rw rw"
plan 2
grep -E 'read_write_count += 1 -> 0' "$work/plan"
! grep -q SeCr3t "$work/plan" || fail "the plan shows a community"
apply
hasnt 'snmp-server community'

step "both access levels, then swapped"
apply -var 'read_only=["aa","bb"]' -var 'read_write=["cc"]'
has '^snmp-server community aa ro'; has '^snmp-server community cc rw'
apply -var 'read_only=["cc","bb"]' -var 'read_write=["aa"]'
has '^snmp-server community aa rw'; has '^snmp-server community bb ro'; has '^snmp-server community cc ro'

step "one access level unmanaged: left alone, except for what the other takes over"
apply -var 'read_only=["dd"]' -var 'read_write=null'
has '^snmp-server community aa rw'; hasnt 'community (bb|cc)'
apply -var 'read_only=["aa"]' -var 'read_write=null'
has '^snmp-server community aa ro'; hasnt 'community (dd|aa rw)'

step "wrong communities are refused without showing them"
for v in '-var=read_only=["SeCr3t x"]' '-var=read_only=["SeCr3t?"]' '-var=read_only=["SeCr3t"] -var=read_write=["SeCr3t"]'; do
  IFS='|' read -ra args <<< "${v// -var/|-var}"
  plan 1 "${args[@]}"
  ! grep -q SeCr3t "$work/plan" || { cat "$work/plan"; fail "the error shows a community"; }
done

step "agent off and on; the communities stay"
apply -var agent=false -var 'read_only=["aa"]'
has '^no snmp-server enable'; has '^snmp-server community aa ro'
apply -var 'read_only=["aa"]'
hasnt '^no snmp-server enable'

step "v3 user: password not in state or plan; other group and no change keep the keys"
key() { grep -oE '^snmp-server usm-user tofu-nms .*' "$work/rc"; }
! grep -q correct-horse "$work/tf/terraform.tfstate" || fail "password in the state"
before=$(key)
apply -var v3_password=another-password
[ "$(key)" = "$before" ] || fail "password sent without a new version"
apply -var v3_group=tofu-b
[ "$(key)" = "${before/tofu-a/tofu-b}" ] || fail "keys changed with the group"
apply -var v3_group=tofu-b -var v3_password=another-password -var v3_version=2
[ "$(key)" != "${before/tofu-a/tofu-b}" ] || fail "new password not sent"
apply -var v3_cipher=
[ "$(key)" = "${before%% priv *}" ] || fail "encryption not removed, or keys wrong: $(key)"
apply
[ "$(key)" = "$before" ] || fail "keys differ from the first time"

step "v3 user: keys changed on the switch are noticed and set again"
sw "snmp-server usm-user tofu-nms tofu-a v3 auth sha SeCr3tSeCr3t priv aes128 SeCr3tSeCr3t"
plan 2
grep -E 'password_wo_version' "$work/plan"
apply
[ "$(key)" = "$before" ] || fail "keys not restored"

step "v3 user: a password that is too short"
plan 1 -var v3_password=SeCr3t
! grep -q SeCr3t "$work/plan" || { cat "$work/plan"; fail "the error shows the password"; }

step "import of the communities and the user"
tofu state rm fs3900_snmp_communities.this fs3900_snmp_user.nms > /dev/null
printf 'import {\n  to = fs3900_snmp_communities.this\n  id = "x"\n}\nimport {\n  to = fs3900_snmp_user.nms\n  id = "tofu-nms"\n}\n' > "$work/tf/import.tf"
plan 2
grep -E '^Plan: 2 to import, 0 to add, 1 to change' "$work/plan" || { cat "$work/plan"; fail "import plan"; }
apply
[ "$(key)" = "$before" ] || fail "keys differ after the import"
rm "$work/tf/import.tf"

step "login keys"
want=$(ssh-keygen -lf "$work/key.pub" | cut -d' ' -f2)
tofu output -json login_keys | grep -F "$want" || fail "fingerprint not listed"

step "destroy"
tofu destroy -auto-approve | tail -n 2
rc; hasnt 'usm-user|snmp-server group'
echo "OK"
