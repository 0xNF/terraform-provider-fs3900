# terraform-provider-fs3900: OpenTofu provider for the FS S3900 switch

`AGENTS.md` is the concept document for this repository.

## Firmware this was built against

Everything here, provider, library, `fs3900cli` and fake switch, was written and
checked against one S3900-24T4S running **FSOS Operation Code 1.7.7, Loader
1.4, hardware 1.0** (`show version`, last read 2026-12-17). Command syntax,
defaults and the running-config format are those of that version; another
version may accept or print things differently, and the provider does not
check which one it is talking to. The same statement is in the provider's
schema description and in `fs3900cli -h` and `fs3900hcl -h` (all from
`cli.TestedFirmware`);
update it when the switch is upgraded and re-verified.

## What this is

An OpenTofu provider plugin (`0xNF/fs3900`) that manages an FS S3900-24T4S switch
declaratively. The switch has no API: the only management surfaces are the CLI
(SSH), a web UI, and SNMP. The provider drives the **CLI over SSH**, doing in Go
what we previously did by hand with `expect`.

- Switch docs (PDF, offline): `../hardware/fs3900_24T4S/`
  - `cli_configuration_guide.pdf` is a guide with worked examples, **not** a full
    command reference. `configuration_guide.pdf` is the web UI guide.
  - `startup1.cfg` is a real saved config from this switch. It is the ground
    truth for what `show running-config` looks like.
- Earlier `expect` work: `../fs_switch_try_new_cert/` (`upload_cert.exp`).
- The switch: `203.0.113.4` (mgmt VLAN 100), SSH host alias `fs-switch`. It is
  a **live switch in production use**. See "Safety" below.
- **Addresses and names in this repository are placeholders.** The
  repository is public, so the management network (`203.0.113.0/24`), the
  host alias, the login name, the key file, and the VLAN names, port
  descriptions and host names in the test fixtures were replaced with
  neutral values. The real connection details are kept outside the
  repository; never write them back in.

## Working notes

Keep these up to date while working; read them before starting.

- `docs/repo/goals.md`: what we are trying to achieve now, and what is deferred.
- `docs/repo/progress.md`: dated log of attempts and findings, newest last.
- `docs/repo/problems.md`: open problems first, resolved ones with their fix.

## Concept

### Transport

One interactive SSH shell per provider instance (`libfs3900/cli`), used serially
behind a mutex. The switch does not support `ssh host command` exec, and has few
vty lines, so we never open parallel sessions.

The session does what `expect` did, with less guessing:

1. Log in, read the first prompt, and learn the hostname from it
   (`Switch-1#` → base `Switch-1`). Every later prompt is matched as
   `<base>[(config...)]#` anchored at the end of the buffer, so output that
   happens to contain `#` does not confuse it.
2. Send `terminal length 0`; additionally answer any `---More---` pager with a
   space, in case that command is not honoured.
   Send `terminal width 300`: the switch hard-wraps output at 80 columns and
   ignores the SSH pty size. Lines still at exactly the width are rejoined.
3. Run one command at a time, wait for the prompt, strip the echoed command.
4. Config changes go `configure terminal` → context (`vlan database`,
   `interface ethernet 1/5`) → commands → `end`, and the session verifies it
   is back at the exec prompt afterwards.

### Reading state: parse `show running-config`

State is read **only** from `show running-config`, never from `show vlan`,
`show interfaces ...` tables. The one exception is the `fs3900_login_keys` data
source: login keys are not in the running-config, only in `show public-key
user`. Reasons:

- We have a real sample of the format (`startup1.cfg`); the `show` tables are
  column-aligned text that differs between firmware versions.
- The running-config is literally the list of commands that produce the
  state, so read and write use the same vocabulary.

The full running-config is fetched once and cached for the session; any write
invalidates the cache. A refresh of all resources costs one `show` command.

Parsing rules (`libfs3900/cli/runningconfig.go`), derived from `startup1.cfg`:

- `!` lines separate blocks. A block starts at `vlan database` or
  `interface <kind> <id>` and runs to the next `!`. Indentation is **not**
  reliable (e.g. `lldp tlv ...` appears unindented inside an interface block),
  and blank lines occur inside interface blocks, so they do not end one.
- The same `interface vlan N` header can appear more than once; blocks merge.
- Settings at their default are omitted. Absence means "default", so the
  provider needs to know the defaults (see "Unverified" below).
- `switchport trunk allowed vlan add <list>` may span several lines; lists
  use `a,b-c` ranges.
- Live output differs from saved config files: VLAN lines are
  ` VLAN <id> name <x>` (upper-case, indented), and VLANs without a name are
  collapsed into ` vlan 1036-1047`. Fixtures for both forms are in
  `libfs3900/cli/testdata/`.

### Writing state

Each resource computes the CLI lines for the diff between state and plan, runs
them in one config-mode batch, then **re-reads the running-config** and stores
what the switch actually reports. If the switch silently ignored a command,
OpenTofu reports an inconsistent result instead of recording a lie.

Errors: a command fails if its output has a line starting with `%` or matching
known error words (`Invalid`, `Error`, `Fail`, `Incomplete`, `mismatch`,
`Unable`, `Warning`...), and, by default, if it prints **anything at
all**: success is silent on this switch. The provider option
`strict_errors = false` (env `FS3900_STRICT_ERRORS`) goes back to the word
list alone, logging other output at debug level. `fs3900cli` always uses
the word list alone, so it can be used to probe.

Confirmation questions: a few commands ask `... Continue <y/n>?` and take
one key, no Enter (seen: leaving MSTP mode). The session answers `y` for
the commands listed in `confirmableRE` (`libfs3900/cli/session.go`) and `n`
for any other, which then fails with the question as its output. Unanswered,
such a question hangs the session until the timeout.
The batch stops at the first failure and the session returns to exec mode.

### Persistence

Config changes land in the running-config only. Saving to flash is explicit:
the `fs3900_save_config` resource runs `copy running-config startup-config`
when its `triggers` change, writing the active config file unless `file_name`
says otherwise. Nothing is saved implicitly, so a reboot rolls back anything
not deliberately saved. That is the escape hatch if a change cuts off
management access.

## Provider surface

| Kind | Name | Purpose |
|---|---|---|
| resource | `fs3900_vlan` | VLAN in `vlan database` (id, name) |
| resource | `fs3900_interface` | Settings of an existing `ethernet 1/N` port or `port-channel N`: description, mode, access VLAN, native VLAN/PVID, trunk tagged VLANs or allow-all, hybrid tagged/untagged VLANs, MTU, shutdown, negotiation, forced speed/duplex, flow control, rate limits, storm control, link traps, STP edge port / BPDU guard / root guard, port security, loopback detection, bound IP and MAC access lists (in/out), QoS trust mode, default priority, queue mode and weights, the five per-port QoS mapping tables, voice VLAN mode and rules, ARP inspection trust and rate, IP and IPv6 source guard with table and binding limits, STP on/off, path cost, port priority and link type, LLDP mode, notification and disabled TLVs, advertised capabilities, DHCP snooping trust and client limit, power-save |
| resource | `fs3900_port_channel` | Link aggregation group: number, static or LACP, member ports |
| resource | `fs3900_spanning_tree` | Bridge-wide spanning tree: on/off, mode, priority, timers |
| resource | `fs3900_mst_configuration` | MSTP region name and revision (MSTP mode only) |
| resource | `fs3900_mst_instance` | One MSTP instance: its VLANs and bridge priority (MSTP mode only) |
| resource | `fs3900_mst_port` | One port's path cost and priority inside one MSTP instance (MSTP mode only) |
| resource | `fs3900_lldp` | Switch-wide LLDP timers |
| resource | `fs3900_loopback_detection` | Loopback detection on/off and its two timers |
| resource | `fs3900_igmp_snooping` | IGMP snooping on/off, version, VLANs, querier and the other switch-wide options |
| resource | `fs3900_igmp_snooping_vlan` | IGMP snooping options of one VLAN: fast leave, timers, static router ports and groups |
| resource | `fs3900_dhcp_snooping` | DHCP snooping on/off, VLANs |
| resource | `fs3900_mld_snooping` | MLD snooping (IPv6 multicast) on/off, version, querier, timers |
| resource | `fs3900_mld_snooping_vlan` | MLD snooping options of one VLAN: fast leave, static router ports and groups |
| resource | `fs3900_voice_vlan` | The voice VLAN: its id, aging time, phone address ranges |
| resource | `fs3900_arp_inspection` | Dynamic ARP inspection on/off, VLANs, extra checks, ARP access list filters, log buffer |
| resource | `fs3900_ip_source_binding` | One static IP source guard entry (MAC, address, VLAN, port) |
| resource | `fs3900_ipv6_source_binding` | One static IPv6 source guard entry |
| resource | `fs3900_qos_queue_map` | Egress queue of each internal priority, switch-wide |
| resource | `fs3900_dos_protection` | DoS protection: four packet checks, on/off each |
| resource | `fs3900_cpu_guard` | CPU guard on/off, watermarks, packet thresholds, trap |
| resource | `fs3900_utilization_alarm` | CPU and memory alarm thresholds |
| resource | `fs3900_rmon_event` | One RMON event (log, trap, description) |
| resource | `fs3900_rmon_alarm` | One RMON alarm above the built-in ones |
| resource | `fs3900_rmon_history` | One RMON history collection on a port, above the built-in ones |
| resource | `fs3900_rmon_statistics` | One RMON statistics collection on a port, above the built-in ones |
| resource | `fs3900_static_mac` | One permanent static MAC table entry |
| resource | `fs3900_mirror_session` | Port mirroring session: source ports, direction, destination |
| resource | `fs3900_vlan_interface` | The switch's IPv4 address in a VLAN (`interface vlan N`) |
| resource | `fs3900_vlan_interface_ipv6` | The switch's IPv6 addresses in a VLAN as one set, IPv6 and router advertisements on/off |
| resource | `fs3900_static_route` | One `ip route` |
| resource | `fs3900_acl` | IP (standard or extended), MAC or ARP access list and its ordered rules |
| resource | `fs3900_user` | Local login account: name, privilege, password as the stored hash |
| resource | `fs3900_management_filter` | One client address range allowed to reach the web UI, SNMP or Telnet |
| resource | `fs3900_management_address` | Address of the out-of-band management port |
| resource | `fs3900_time` | NTP client and servers, SNTP servers, predefined time zone |
| resource | `fs3900_dns` | The switch's DNS client: lookup, name servers, default domain |
| resource | `fs3900_system` | Hostname (CLI prompt), location, contact, LLDP system name, jumbo frames |
| resource | `fs3900_logging` | Logging on/off, remote syslog servers |
| resource | `fs3900_services` | SSH, Telnet, HTTP, HTTPS servers and the SNMP agent on/off (SSH cannot be turned off) |
| resource | `fs3900_snmp_communities` | All SNMP v1/v2c communities as one setting; undeclared ones show in the plan and are removed |
| resource | `fs3900_snmp_community` | One SNMP v1/v2c community string and its access |
| resource | `fs3900_snmp_trap_target` | One SNMP v1/v2c trap receiver |
| resource | `fs3900_snmp_view` | SNMP v3 view: included and excluded OID subtrees |
| resource | `fs3900_snmp_group` | SNMP v3 group: security level and its read/write/notify views |
| resource | `fs3900_snmp_user` | SNMP v3 user: group, protocols, and write-only passwords or the keys as the switch stores them |
| resource | `fs3900_config_lines` | Raw config lines in one context (global, or a block such as `interface ethernet 1/5`), for features without a typed resource |
| resource | `fs3900_save_config` | `copy running-config startup-config` on trigger change |
| data source | `fs3900_running_config` | Raw running-config text |
| data source | `fs3900_login_keys` | SSH public keys the login accounts accept |

`fs3900_interface` adopts a port that already exists; it cannot create or
delete one. `destroy` only forgets it and leaves the switch untouched.
Any argument left unset in HCL is not managed (read, never written), so
adopting a port changes nothing until an argument says so. To clear a value,
set it explicitly: `description = ""`, `mtu = 0`.

`fs3900_time`, `fs3900_dns`, `fs3900_system`, `fs3900_logging`,
`fs3900_services`, `fs3900_spanning_tree`, `fs3900_loopback_detection`,
`fs3900_igmp_snooping`, `fs3900_dhcp_snooping`, `fs3900_mld_snooping`,
`fs3900_voice_vlan`, `fs3900_arp_inspection`, `fs3900_dos_protection`,
`fs3900_cpu_guard`, `fs3900_utilization_alarm` and `fs3900_lldp` are singletons built from a
field table in `internal/provider/global_settings.go` (flag, default-on flag,
single value, number with a default, list of values, each tied to a line or
line prefix of the global config).
Adding a setting of one of those shapes is one table row. Like
`fs3900_interface` they only write what is set and do nothing on destroy.
`fs3900_igmp_snooping_vlan` and `fs3900_mld_snooping_vlan` are built from the same kind of table, keyed by
VLAN id (`key` in `globalSettings`); being keyed, it puts its settings back
to their defaults on destroy.

`fs3900_vlan_interface` and `fs3900_static_route` can cut off the provider
and its user, so each refuses the change that certainly would: changing or
removing the address the SSH session is connected to (`Client.PeerIP`), and
removing the default route. `fs3900_user` likewise refuses to change or
delete the account the provider logs in as. All can still be imported and
read. The guards were run against the real switch on 2026-12-17 with the
operator at the console: each refused, and nothing was sent.

`fs3900_vlan_interface_ipv6` refuses likewise when the session runs over an
IPv6 address it would remove. The IPv4 and IPv6 resources share
`interface vlan N`: each removes only its own lines on destroy, and the last
one takes the empty interface along.

`fs3900_user` takes the password as the 32-digit hash the switch prints
(`username X password 7 <hash>`), which reads back exactly; there is no
clear-text password argument. The hash is required: `username X privilege N`
alone creates the account with `username X nopassword`. On create the
password line is sent first.

`fs3900_snmp_communities` holds the communities in two sensitive sets, and
their numbers in `read_only_count` and `read_write_count`, which is what a plan
can show. An access level that is not set is not managed, except that a
community the other one lists moves there.

`fs3900_snmp_user` takes write-only passwords or the stored keys. The state
only ever holds the keys. They are planned as unknown only when the passwords
will be sent: on create, or when `password_wo_version` or a protocol changes;
a new group is set with the keys. When a refresh finds other keys than before,
it clears `password_wo_version` in the state, so that the plan shows the
drift and the apply sends the passwords again.

`fs3900_config_lines` is the escape hatch. It recognises a line only by
finding it verbatim in that context of the running-config, so lines must be
written the way the switch prints them. A command the switch accepts but
prints differently, or not at all because it is the default, fails the apply
with a message showing what the context contains (seen live: `capabilities
100full` on a copper port is accepted and not printed, being a default). Dropped lines are
undone with `no <line>`, overridable per line through `undo`. It does not
know what typed resources manage; keeping them apart is up to the author.
Which features get typed resources, and in what order, is in
`docs/repo/goals.md`.

Provider config (each also via env `FS3900_*`): `host`, `port`, `username`,
`password`, `private_key` / `private_key_file`, `use_ssh_agent`,
`ssh_agent_identity_file`, `enable_password`, `known_hosts_file`, `host_key`, `insecure_ignore_host_key`, `strict_errors` (default true),
`timeout`.

Host keys are verified against `known_hosts` by default. The host key
algorithms offered are restricted to the key types `known_hosts` already has
for the host, so a server that also offers an unknown RSA key does not trip a
false "host key changed" (this happens with plain `ssh fs-switch` today).

## Layout

```
main.go                     plugin entry point
go.mod                      the provider module
go.work                     joins the two modules for local work
libfs3900/                  the library: its own Go module, no OpenTofu dependencies
  go.mod
  cli/                      SSH session, prompt handling, running-config parser
  fakeswitch/               in-process SSH server imitating the switch CLI (tests)
  cmd/fakeswitch/           the same fake as a standalone binary, for tofu e2e runs
  cmd/fs3900cli/            run CLI commands on a switch through the session code
cmd/fs3900hcl/              print import blocks and resources for a switch as it is
internal/provider/          provider, resources, data sources
examples/basic/             read-only starting point for the real switch
examples/fake/              exercises nearly every resource; meant for the fake
examples/fake-snmp/         the full set of communities, v3 password, login keys; for the fake
examples/resources/, examples/data-sources/, examples/provider/
                            one example per docs page, with its import block
examples/dev.tfrc.example   template of the dev override that makes tofu use the local build
e2e_fake.sh                 tofu apply/update/error/destroy against the fake
e2e_snmp.sh                 the same for examples/fake-snmp
e2e_ipv6.sh                 the same for fs3900_vlan_interface_ipv6; all three can run side by side
.goreleaser.yml             release build of the provider (zips, checksums, signature)
terraform-registry-manifest.json   tells registries the plugin protocol version (6)
.github/workflows/test.yml  vet, unit tests, tagged-library build, e2e against the fake
.github/workflows/release.yml  runs GoReleaser when a v* tag is pushed
docs/index.md, docs/resources/, docs/data-sources/
                            registry docs, generated: do not edit by hand
templates/                  page templates for them, including the sidebar categories
gen_docs.sh                 regenerates the registry docs
docs/images/                pictures used by README.md
docs/repo/                  working notes: goals.md, progress.md, problems.md
```

## Two modules

The repository holds two Go modules, so that the switch can be driven from
Go without pulling in the provider:

- `libfs3900/` (`github.com/0xNF/terraform-provider-fs3900/libfs3900`):
  session, running-config parser, fake switch, `fs3900cli`. It depends on
  `golang.org/x/crypto` only and must never import the provider or
  anything from HashiCorp.
- The root module is the provider. Its `go.mod` requires a tagged version
  of the library (`libfs3900 v0.1.2`), like any outside consumer would.
  `go.work` makes local builds, `go vet` and `go test` use the working
  copy of the library instead, and lets them address both modules from
  the root; `./...` alone covers only the root module.

The library knows how to talk to the switch and read its config. Which
commands a change needs, the defaults and the guards are still in
`internal/provider`. `cli.ConfigFromEnv` reads the `FS3900_*` variables
for command-line tools.

Releasing a library change the provider depends on:

1. Commit the change under `libfs3900/`.
2. Tag that commit `libfs3900/vX.Y.Z` (the prefix is how Go finds versions
   of a module in a subdirectory).
3. In the root, `go get github.com/0xNF/terraform-provider-fs3900/libfs3900@vX.Y.Z`
   and commit `go.mod` and `go.sum`. That needs the tag pushed, or the
   repository URL redirected to this checkout (`url.<path>.insteadOf`
   with `GOPROXY=direct`), which is how the first versions were resolved before the
   first push.

Because of `go.work`, local builds do not notice a forgotten step 2 or 3:
`GOWORK=off go build ./...` shows what a user of the published provider
would get. Push tags along with the branch.

Never move a library tag that was pushed: Go's module proxy keeps the first
copy of a version for good, and checksums stop matching. Tag a new version.

## Registry docs

The OpenTofu registry shows `docs/index.md`, `docs/resources/` and
`docs/data-sources/` as they are at the release tag. `./gen_docs.sh`
generates them with `tfplugindocs` from the schema descriptions, `templates/`
and `examples/`. Run it after changing any of those and commit the result
before tagging: a published version cannot be corrected.

A new resource needs `examples/resources/<type>/resource.tf`, an
`import-by-string-id.tf` there if it can be imported, and its name in the
category list of `templates/resources.md.tmpl`.

## Releasing the provider

Pushing a tag `vX.Y.Z` (no prefix; `libfs3900/...` tags release nothing)
runs `.github/workflows/release.yml`: GoReleaser builds one zip per OS and
architecture against the tagged library (`GOWORK=off`), writes the
`SHA256SUMS` file with the registry manifest in it, signs it with GPG and
publishes a GitHub release. It needs the repository secrets
`GPG_PRIVATE_KEY` and `GPG_PASSPHRASE`; registries verify with the matching
public key. Only the provider binary is released; `fs3900cli`,
`fs3900hcl` and `fakeswitch` are built from source.

To try the build locally without signing or publishing:
`GORELEASER_CURRENT_TAG=v0.0.0 GPG_FINGERPRINT=none goreleaser release
--snapshot --clean --skip=sign,publish` (checked with GoReleaser 2.20.6).

The workflows pin each action to a commit, with the version in a comment;
update both together.

## Build and test

```
go build -o terraform-provider-fs3900 .
go test ./... ./libfs3900/...       # unit + fake-switch tests, no network
```

Run `tofu` against the local build with the dev override (skip `tofu init`):

```
TF_CLI_CONFIG_FILE=$PWD/examples/dev.tfrc tofu -chdir=examples/basic plan
```

End-to-end against the fake, seeded with the real saved config:
`./e2e_fake.sh` (three parts, run in parallel), `./e2e_snmp.sh` and `./e2e_ipv6.sh`. To poke at it by hand, run
`go run ./libfs3900/cmd/fakeswitch -config ../hardware/fs3900_24T4S/startup1.cfg` and
export the `FS3900_*` variables it prints.

`examples/dev.tfrc` is not tracked, because it holds an absolute path to
this directory: copy `examples/dev.tfrc.example` and fill the path in.

Adopting an existing switch: `fs3900hcl` prints an import block and a
resource for every VLAN, Ethernet port, port-channel, VLAN interface, static
route, mirror session, management filter, the out-of-band address and
switch-wide singleton as currently configured (SNMP communities, login
accounts and static MAC entries are only counted in a comment). Put that
in a module, run `tofu plan`: it should report only imports and no changes
(verified on the real switch: 55 imported, nothing to change; with today's
resources the plan reads 68 to import, nothing to change; 73 with scratch
MSTP and per-VLAN IGMP settings present, 2026-12-17). Importing only
reads from the switch.

```
go build -o fs3900hcl ./cmd/fs3900hcl
./fs3900hcl > switch.tf             # uses the FS3900_* environment variables
```

Debugging: `TF_LOG_PROVIDER=DEBUG` logs every command sent and the output
received. Login passwords are never logged, and `cli.Redact` hides the secrets
in commands (SNMP communities, v3 passwords and keys, password hashes), in the
log and in error messages. A new command that carries a secret needs a pattern
there. `secretMatches` validates secrets without printing them; the
framework's own validators show the value.

## What is verified against the real switch

Firmware: Operation Code 1.7.7, Loader 1.4. Method, dates and raw
observations are in `docs/repo/progress.md`.

Executed on the real switch through this provider (2026-12-16), on scratch
VLANs 2000/2001 and link-down ports 1/5 and 1/6:

- Login lands in privileged mode at `Switch-1#`; `terminal length 0`;
  `terminal width 300`; `show running-config` and its format.
- VLAN: `vlan <id> name <x>` creates and renames in place; `no vlan <id>`
  deletes. `no vlan` on a VLAN that does not exist is silently accepted.
- Interface: `description` / `no description`, `switchport mode
  access|trunk|hybrid`, `switchport access vlan`, `switchport trunk native
  vlan`, `switchport trunk allowed vlan add|remove|all`, `no switchport trunk
  allowed vlan`, `switchport hybrid pvid`, `switchport hybrid allowed vlan add
  <list> tagged|untagged` / `remove <list>`, `switchport mtu` / `no switchport
  mtu`, `power-save`, `shutdown`, `negotiation`, `flowcontrol`,
  `speed-duplex <x>`, `rate-limit input|output <kbps>`, `storm-control
  broadcast|multicast|unknown-unicast packet-rate <pps>`, `snmp-server
  enable port-traps link-up-down` and their `no` forms. `interface
  port-channel N`, `channel-group N mode on|auto`, `no channel-group`,
  `no interface port-channel N`. `spanning-tree priority|hello-time|max-age|
  forward-time|transmit-holdcount <n>` and their `no` forms, and per port
  `spanning-tree edgeport [auto|bpdu-guard]`, `spanning-tree guard root`.
  `loopback-detect enable|packet-interval|recovery-interval`, `dhcp
  snooping`, `ip igmp snooping` (on and straight off again),
  `mac-address-table static`, `monitor session`, `port security [max-mac-count
  <n>|action <x>]`, each with its `no` form.
- Every one of these prints nothing on success. `end` returns to exec mode.
- `copy running-config startup-config` asks `Startup configuration file name:`
  with **no default**; Enter alone gives `Invalid file name.` The provider
  answers with the file `dir` marks `Config ... Active`
  (`fs_s3900_startup1.cfg`). Success prints `Flash programming started.` /
  `Flash programming completed.` / `Success.`
- `fs3900_save_config` as a resource: saves on create and on trigger change.
- Global settings, each set and removed: `ntp client`, `ntp server <x>`,
  `sntp server <x>`, `sntp poll <n>`, `clock timezone-predefined <zone>`,
  `dns domain-lookup`, `dns server <ip>`, `dns domain <name>` (all removed
  with `no ...`; a list entry with `no <prefix> <value>`), and
  `snmp-server system-location <text>` (changed, not removed),
  `logging server address <ip>`, `logging on` / `no logging on`,
  `snmp-server community <word> ro` / `no snmp-server community <word>`,
  `service http enable` / `no service http enable`,
  `hostname <word>` / `no hostname`.
  `clock timezone NAME hours N` is stored as `clock timezone NAME hours N
  minute 0` and removed with `no clock timezone-predefined`.
- Full `tofu` cycles: apply, no-op plan, update, mode changes, destroy.
- `tofu import` of the whole switch (27 VLANs, 28 ports) from generated HCL;
  it sent nothing but `show running-config`, and the next plan was empty.

Behaviours of this switch the provider is built around:

- **Implicit VLAN creation.** Referencing an unknown VLAN from a port does
  not fail; the switch creates it, unnamed. `fs3900_interface` therefore
  refuses to reference a VLAN missing from the VLAN database.
- **Deleting a VLAN in use is dangerous.** `no vlan` was refused once
  (`67108891:Failed:Delete vlan fail.`) and accepted once for a VLAN that was
  a trunk's native VLAN. The port was left pointing at a VLAN that no longer
  existed and could not be given an access VLAN afterwards (`Failed to set
  PVID`). `fs3900_vlan` refuses to delete a VLAN any interface refers to.
  **Never run `no vlan` by hand on a VLAN that ports still use.**
- **One untagged VLAN (PVID) per port**, shown as `switchport access vlan`,
  `switchport trunk native vlan` or `switchport hybrid pvid` by mode. It
  carries over from access to trunk or hybrid. Going back to access was seen
  to reset it to 1, so the provider always sends the access VLAN explicitly.
  A mode change discards the memberships of the mode being left.
  `ModifyPlan` marks unset VLAN attributes unknown when the mode changes.
- **Leftover membership.** Changing a trunk's native VLAN leaves the old one
  on as a tagged member. The provider therefore applies in two steps and
  re-reads in between before computing membership changes.
- **Trunk lists never show the native VLAN.** It is always carried, and
  removing it is silently ignored. `trunk_allowed_vlans` is the tagged VLANs
  only; listing the native VLAN is an error.
- **`switchport trunk allowed vlan all`** is printed literally; while it is on,
  add and remove are silently ignored. `no switchport trunk allowed vlan`
  resets membership to VLAN 1. Modelled as `trunk_allowed_all`.
- **Hybrid is the default mode** and prints no mode line. A hybrid port is an
  untagged member of VLAN 1 by default (not printed); the switch prints
  `... allowed vlan remove 1` when that is gone. Same `remove 1` line on
  trunks whose native VLAN is not 1.
- **Mode-specific commands.** A mode's VLAN commands on a port in another
  mode answer `Port mode mismatch, port N` (no `%`). The provider only sends
  them in the matching mode and rejects configs that mix them.
- **Forced speed.** `speed-duplex 100full` is the default on copper ports
  and is not printed; other values are. `speed-duplex 1000full` on a copper
  port answers `Warining!Unable to force full-duplex 1000m for copper
  interface, ethernet 1/9` (sic, no `%`) and changes nothing. `unable` and
  both spellings of `warning` count as errors. `speed_duplex = ""` means the
  default; setting the default value by name would never read back.
- **Spanning tree** is on, in RSTP mode, with no line in the config; this
  switch is the root bridge. Priority and timers print only when not at
  their defaults (32768, hello 2, max-age 20, forward 15) and go back with
  `no spanning-tree <x>`. There is no `no spanning-tree mode`;
  `spanning-tree mode rstp` sets the default and prints nothing.
  Per port, edge port has three states: automatic (default, nothing
  printed, set with `spanning-tree edgeport auto`), `spanning-tree
  edgeport`, and `no spanning-tree edgeport`, which is printed as such.
- **Leaving MSTP asks for confirmation.** `spanning-tree mode stp|rstp`
  while in MSTP mode prints `The configurations specific for MSTP mode will
  be lost. Continue <y/n>?` and waits for one key. Entering MSTP adds a
  `spanning-tree mst configuration` block to the config. `spanning-tree
  mode stp|mstp` are printed as typed, off is `no spanning-tree enable`.
  Mode changes and off/on took 8 to 15 s each and never cut the SSH session
  (2026-12-17, this switch being the root bridge).
- **MSTP settings need MSTP mode.** `spanning-tree mst configuration`
  (prompt `(config-mstp)`) can be entered in any mode, but outside MSTP
  `region X` answers `Failed to set name`. Inside: `region WORD`, `revision
  N`, `instance N vlan <list>` (printed merged, `instance 1 vlan
  100,1000-1002`), `instance N priority P`; each has a silent `no` form
  (`no instance N vlan <list>`, `no region`, `no revision`). Leaving MSTP
  wipes the block and the per-port `spanning-tree instance N ...` lines;
  afterwards `no spanning-tree instance 1 path-cost` answers `The MSTP 1
  does not exist`. `fs3900_mst_*` refuse to write outside MSTP mode.
  Per port: `spanning-tree instance N path-cost C` and `... port-priority
  P`, printed as typed, removed with `no` and the line without its value.
  An instance that does not exist answers `The MSTP 2 does not exist`, and
  removing an instance's last VLAN drops the instance's per-port lines.
  **The cost can be set on any port but only reset on a member**: `no
  spanning-tree instance 1 path-cost` on a port in none of the instance's
  VLANs answers `Failed to set MSTP cost on ethernet 1/9` (the priority
  resets fine). `fs3900_mst_port` turns that into a warning on destroy,
  since the line goes with the instance, and into an explained error on
  update.
  Instance 0's port priority is the same setting as `spanning-tree
  port-priority` (each prints both lines); instance 0's path cost printed
  as its own line only.
- **Per-port spanning tree and LLDP.** `spanning-tree path-cost N`,
  `port-priority N` (default 128, set by value to reset; also prints a
  `spanning-tree instance 0 port-priority N` line), `link-type
  auto|point-to-point|shared` (auto prints nothing), `spanning-tree port
  disable|enable` (only `disable` is printed). LLDP per port: `lldp
  disable`, `lldp enable rxonly|txonly|txrx`; txrx is the default and
  prints nothing; bare `lldp enable` is incomplete.
- **LLDP timers** default to msg-tx-interval 30, msg-tx-hold 4,
  reinit-delay 2, tx-delay 2, notification-interval 5, and print only when
  different.
- **DHCP snooping.** `dhcp snooping vlan N` one VLAN per command, printed
  merged as `dhcp snooping vlan 1,2000`. Per port `dhcp snooping trust` and
  `dhcp snooping max-number N`; the latter is printed **unindented** inside
  the interface block. There is no `ip dhcp snooping` form.
- **IGMP snooping.** `ip igmp snooping version 1|2|3` (2 is the default,
  not printed), `ip igmp snooping vlan N` one line per VLAN. **Querier and
  discard-unknown are on by default** and print only when off (`no ip igmp
  snooping querier`, `no ip igmp snooping discard-unknown`). Flags printed
  when on: `proxy-reporting`, `router-alert-option-check`, `tcn-flood`,
  `tcn-query-solicit`, `version-exclusive`. Numbers printed away from
  their defaults: `mrouter-aging-interval` (300),
  `unsolicited-report-interval` (400). `priority <0-7>` and
  `mrouter-forward-mode dynamic` print when set and are not modelled;
  they work through `fs3900_config_lines` (run live), but are removed
  without their value (`no ip igmp snooping priority`), so each needs an
  `undo` entry: `no <line>` with the value is invalid input.
  `ip igmp snooping vlan N fast-leave by-host-ip` replaces the plain
  `fast-leave` line and is removed with `no ... fast-leave` only; it is
  not modelled either (`fast_leave` reads false while it is set, and
  setting `fast_leave` would replace it), and needs the same `undo`.
  Per VLAN, each option is its own line `ip igmp snooping vlan N <option>`:
  `fast-leave`, `general-query-suppression`, `mrd`, `version-exclusive`
  (flags), `version` (absent: the switch-wide one), `query-interval` (125),
  `query-max-response-time` (100, tenths of a second),
  `last-member-query-interval` (10), `last-member-query-count` (2),
  `proxy-address A.B.C.D`, `proxy-reporting enable|disable`, `mrouter
  interface ethernet 1/N`, `static-group <group> interface ethernet 1/N`.
  Each goes with `no` and the line without its value (list entries with
  the whole line). A static router port must be a member of the VLAN:
  `Failed to add VLAN 2000 static m'cast router port`. **`no ip igmp
  snooping vlan N` leaves that VLAN's option lines in place.**
- **MLD snooping.** `ipv6 mld snooping` is one switch for all VLANs.
  Printed away from their defaults: `version` (2), `query-interval` (125,
  range 60-125), `query-max-response-time` (10 s), `robustness-variable`
  (2), `mrouter-aging-interval` (300), `unknown-multicast mode flood`
  (default `to-router-port`); `querier` is off by default and printed when
  on. `proxy-reporting` and `unsolicited-report-interval` are accepted and
  never printed, so not modelled. Per VLAN: `ipv6 mld snooping vlan N
  fast-leave`, `... mrouter interface ethernet 1/N` (the port must be a
  member: `Failed to add VALN 2000 static multicast router port`, sic),
  `... static-group <ipv6> interface ethernet 1/N`. **Most MLD lines are
  printed with a leading space although they are global**; the parser
  keeps every `ipv6 mld snooping` line global.
- **Voice VLAN.** Global `voice vlan N` (`no voice vlan`), `voice vlan
  aging <minutes>` (1440 default), `voice vlan mac-address <mac> <mask>
  [description X]`, printed in upper case with the description quoted and
  removed with `no voice vlan mac-address <mac> <mask>` (the mask is
  required). Per port `voice vlan auto|manual` (`no voice vlan`), `voice
  vlan rule oui|lldp` (OUI on by default, printed as `no voice vlan rule
  oui` when off; switching the last rule off answers `Fail to set voice
  vlan rule.`; **both rule lines are only printed while a mode is set**),
  `voice vlan security`, `voice vlan set cos <0-6>` (6 default). Seen on a
  hybrid port; whether an access port accepts a mode was not tried.
- **Per-port QoS.** `qos map trust-mode cos|dscp|ip-precedence` (cos
  default), `switchport priority default <0-7>` (0), `queue mode
  wrr|strict|strict-wrr <8 flags>` (wrr default; printed unindented),
  `queue weight <8 weights>` (default `1 2 4 6 8 10 12 14`; printed
  unindented). In strict mode the weight line is hidden and `no queue
  weight` answers `Failed to set default queue weights on ethernet 1/9`;
  setting the default weights by value always works.
- **QoS mapping tables.** Values are an internal priority (PHB, 0-7) and
  a drop precedence, which is 0, 1 or 3: **2 is accepted and silently
  ignored**, so the provider rejects it. Per port: `qos map cos-dscp
  <phb> <drop> from <cos> <cfi>...` (default: PHB = CoS, drop 0), `qos map
  dscp-mutation <phb> <drop> from <dscp>...` (up to 8 per command; default
  PHB = DSCP/8, drop 0 1 0 3 0 1 0 3 within each eight), `qos map dscp-cos
  <cos> <cfi> from <phb> <drop>...` (default CoS = PHB, CFI 0), `qos map
  default-drop-precedence <drop> from <phb>...` (default 0), `qos map
  ip-port-dscp tcp|udp <port> to <phb> <drop>` (none by default), `qos map
  ip-prec-dscp` with eight PHB/drop pairs (default `0 0 1 0 ... 7 0`).
  **An entry equal to its default is not printed**, entries sharing a
  value are merged into one line, and a new value moves the entry between
  lines. Reset with `no qos map <table> <keys>` (the keys alone, no value
  and no `from`), `no qos map ip-port-dscp tcp|udp <port>`, `no qos map
  ip-prec-dscp`. Switch-wide: `qos map phb-queue <queue> from <phb>...`,
  defaults 2 0 1 3 4 5 6 7, **printed with a leading space among the
  global lines**; the parser keeps it global. The provider's map
  attributes hold exactly the printed entries, so listing a default value
  fails the apply. Class maps and policy maps are not modelled. Seen on a
  link-down port, except the queue map, where priority 1 was moved to
  queue 1 for a few minutes.
- **ARP inspection.** `ip arp inspection`, `ip arp inspection vlan N`
  (printed merged with ranges, `vlan 2000-2001`; a VLAN that does not
  exist is accepted and not created), `ip arp inspection validate
  dst-mac|ip|src-mac`: **adding is per word, removing only all together**
  (`no ip arp inspection validate`; with a word it is invalid input), one
  line printed per word. `ip arp inspection log-buffer logs N interval M`
  is one line for both numbers, defaults 20 and 10 (not printed), reset
  with `no ip arp inspection log-buffer logs`. ARP access lists: `arp
  access-list NAME` (printed in lower case, unlike IP and MAC lists; just
  entering the context creates the list), rules `permit|deny
  [request|response] ip <src> [<dst>] mac <src> [<dst>] [log]`, printed
  with the omitted destinations filled in as `any`. Applied with `ip arp
  inspection filter NAME vlan N [static]`; the same list again with or
  without `static` replaces the line, a VLAN that does not exist is
  silently ignored, and deleting the list drops the filter. Per port `ip
  arp inspection trust`, `ip arp inspection limit rate <0-2048>` (15
  default) or `limit none`, reset with `no ip arp inspection limit`.
- **IP source guard.** Per port `ip source sip|sip-mac`, off with `no ip
  source` (`no ip source sip-mac` is invalid). `ip source mode acl|mac`
  picks the table (MAC is the default and prints nothing; `no ip source
  mode` goes back to it). Each table has a per-port limit, `ip source
  mode acl|mac max-binding <1-32>`, default 16; `ip source max-binding N`
  is the ACL table's and prints as `ip source mode acl max-binding N`.
  IPv6: `ipv6 source sip` (`no ipv6 source`), `ipv6 source max-binding
  <1-5>` (default 5), entries `ipv6 source binding mac M vlan V ipv6 A
  interface ethernet P` (address printed in lower case), removed with `no
  ipv6 source binding <mac> <address>`. **Bare `no ipv6 source binding`
  is offered by the help and would remove them all; never send it.** Static
  entries: `ip source binding [mode acl|mac] mac M vlan V ip A interface
  ethernet P`, always printed with the mode (acl when omitted), MAC in
  lower case; removed with `no ip source binding mode T <mac> <ip>`. All
  of it seen on a link-down port: nothing was filtered for real.
- **DoS protection.** `dos-protection land|tcp-null-scan|tcp-syn-fin-scan|
  tcp-xmas-scan`, each off by default, printed when on, `no` to remove.
  This firmware has no other DoS options (no flooding or smurf limits).
- **CPU guard and utilization alarms.** `cpu guard` (off by default),
  `cpu guard high-watermark|low-watermark <20-100>` (90 / 70), `cpu guard
  max-threshold|min-threshold <50-500>` pps (500 / 50), `cpu guard trap`;
  `cpu rising|falling <1-100>` (90 / 70) and `memory rising|falling` (90 /
  70). Defaults are not printed; each has a `no` form. **An upper value
  must stay above its lower one**: `cpu rising 50` with falling at 70
  answers `Failed to set rising threshold of CPU utilization alarm.`
  (likewise `Failed to set CPU guard low watermark.`), so the provider
  orders a pair's two commands so that they never cross (`above` in the
  settings table).
- **RMON has built-in entries that are not printed.** For port N: alarm N
  (`1.3.6.1.2.1.16.1.1.1.6.N`, 30 s, delta, rising 892800, falling 446400,
  no events), statistics entry N, history entries 2N-1 (1800 s) and 2N
  (30 s), 50 buckets each. **Creating an entry with a built-in index
  replaces the built-in one, even from another port, and deleting it then
  leaves `no rmon alarm N` / ` no rmon collection history N` in the config**
  (under the port the built-in belonged to). Sending the built-in
  definition again removes that line. The provider therefore only accepts
  alarm and statistics indexes from 29 and history indexes from 57.
  Forms: `rmon event N [log] [trap COMMUNITY] [description WORD] [owner
  WORD]` (no built-ins; `no rmon event N` on a missing one: `Failed to
  delete the entry.`), `rmon alarm N <oid> <seconds> absolute|delta
  rising-threshold R [event] falling-threshold F [event] [owner WORD]`
  (printed with both event indexes, 0 for none; an event that does not
  exist is accepted), per port `rmon collection history N [owner WORD]
  [buckets B] [interval S]` (always printed with buckets and interval,
  defaults 50 and 1800, owner first; the help does not offer `owner`
  together with `buckets` but the switch accepts it in that order) and
  `rmon collection stats N [owner WORD]`. Collection lines are printed
  with two spaces before the index. Sending an entry again replaces all
  of it. Descriptions and owners are one word.
- **SNMP trap receivers.** `snmp-server trap target-address <ip> <community>
  [version 1|2c] [udp-port N]`, printed in full with `version 1 udp-port
  162` as defaults. The switch adds `snmp-server notify-filter <n> remote
  <ip>` on its own and removes it with the target (`no snmp-server trap
  target-address <ip>`). `snmp-server trap enable authentication` printed
  nothing.
- **SNMP v3.** `snmp-server view NAME OID included|excluded` (one line
  per OID; `no snmp-server view NAME [OID]`), `snmp-server group NAME v3
  noauth|auth|priv [read V] [write V] [notify V]` (`no snmp-server group
  NAME v3 LEVEL`), `snmp-server usm-user NAME GROUP v3 auth md5|sha <pw>
  [priv des56|3des|aes128|aes192|aes256 <pw>]`. A user is stored and
  printed as `... v3 encrypted auth sha <40 hex> priv aes128 <40 hex>`, and
  that form can be sent back as is (32 hex for md5). Removed with `no
  snmp-server usm-user NAME v3`, without the group. Passwords need 8
  characters. `fs3900_snmp_user` takes the keys, not passwords; they depend
  on the switch's engine ID.
- **Advertised capabilities** print only where they differ from the port's
  defaults. On a 1G copper port 10half, 10full, 100half, 100full and
  1000full are on (`no capabilities X` is printed when one is off) and
  flowcontrol and symmetric are off (`capabilities X` when on). Switching
  on one that is already on prints nothing. The SFP+ ports differ: 1/27
  and 1/28 print `capabilities 100full`.
- **LLDP TLVs** are all sent by default; a disabled one prints as `no lldp
  tlv <class> <name>` (classes `basic`, `med`, `8021-org-specific`,
  `8023-org-specific`). `no lldp tlv med med-cap` also turns `med
  ext-power` off and `lldp tlv med med-cap` brings both back; `lldp tlv
  med ext-power` alone answers `Failed to configure the MED TLVs.` (no PoE
  here), so the provider never sends it. `lldp notification` is on by
  default and prints `no lldp notification` when off.
- **MAC access lists.** `mac access-list NAME`, printed `MAC access-list
  NAME`; rules like `permit host 00-11-22-aa-bb-55 any`, `deny any any VID
  100`, `permit any any ethertype 0800`. The switch rewrites `vid` to `VID`
  and addresses to dashed lower case. Bound with `mac service-acl NAME
  in|out`.
- **ACL binding.** `ip service-acl NAME in|out` in interface context,
  printed the same. A second bind in the same direction replaces the first.
  A list that does not exist: `Failed to enable ingress IP access-group on
  eth 1/9.` `no ip service-acl NAME in` is silent even when nothing is
  bound. **Deleting a list silently removes its bindings.** Seen on a
  link-down port; no traffic was filtered.
- **At most three NTP servers.** A fourth answers `Fail to set NTP server
  <ip>.` List settings are therefore diffed remove-first. NTP only works
  with servers given by IP address while `dns domain-lookup` is off; with
  `ntp client` and an IP server the clock was right within seconds.
- **Login accounts.** `username X privilege N` alone creates the account
  with `username X nopassword`. `username X password 0 <clear>` is stored
  and printed as `password 7 <32 hex>`, and that form can be sent back as
  is. **The hash is plain unsalted MD5 of the password** (checked
  2026-12-17 with a random password: `printf %s "$pw" | md5sum` equals the
  stored value; the user name is not mixed in). Treat hashes as nearly as
  sensitive as the passwords. Privilege line prints before the password line. `no username X`
  removes both; for a user that does not exist it answers
  `92537607:Failed:No available entry for user name.` The removed default
  account shows as `no username guest`.
- **Management client filters.** `management http-client|snmp-client|
  telnet-client <start> [<end>]`, always printed with both addresses.
  `all-client` is shorthand for all three. Removed with `no management
  <x>-client <start>` (giving the end address is invalid). **Every change
  to the telnet list closes the SSH session that made it**, mid-command;
  the change is applied. New SSH logins from an address outside the telnet
  list still worked, so the list does not seem to cover SSH.
  The filters are **IPv4 only**: inline help offers `A.B.C.D` and nothing
  else. `management ipv6 address|enable` is the out-of-band port's own
  IPv6 address, not a filter.
- **`management ip address`** is the out-of-band port ("Craft interface" in
  `show ip interface brief`), 192.168.1.1/24 here. Setting it replaces the
  address. The `no` form needs address and mask and was not run.
- **Access lists.** Created by entering them: `ip access-list NAME`
  (standard, prompt `(config-std-acl)`) or `ip access-list extended NAME`;
  there is no `standard` keyword. Printed as `IP access-list NAME` with a
  capital `IP`, rules indented below; an empty list is the header line
  alone. Rules are `permit|deny ...`, removed with `no <rule>`, and new ones
  go to the end. The switch rewrites some words (`tcp` is printed `TCP`), so
  `fs3900_acl` takes rules as printed and refuses others, like
  `fs3900_config_lines`.
- **Layer 3.** `interface vlan N` creates the VLAN interface, ` ip address
  <addr> <mask>` under it sets the address, `no interface vlan N` removes
  both. Routes are `ip route <dest> <mask> <gateway>`, removed with `no` and
  the same line. Seen on scratch VLAN 2000 with 192.0.2.0/24 only.
- **IPv6 on a VLAN interface** (by hand and through tofu on scratch VLAN 2000
  without ports, 2026-12-26). The lines are printed in the second `interface
  vlan N` block, the IPv4 address in the first. `ipv6 enable` and `ipv6 address <addr>/<len>` are separate
  lines. An address turns IPv6 on without the first; `no ipv6 enable` then
  answers `Failed to disable IPv6 processing because there is an explicit
  IPv6 address.`, and removing the last address leaves `ipv6 enable` in
  place if it was there. Prefix lengths 64, 76 and 128 were accepted.
  Addresses are printed shortened and in lower case, sorted. **One address
  per subnet**: `Failed to add IPv6 address. Overlapped with existing
  address.`, so a change within a subnet removes first. Removal needs the
  prefix length; a missing address answers `Failed to delete IPv6 address.`
  `ipv6 address fe80::1 link-local` is printed as typed; `2001:db8:0:2::1/64
  eui-64` is printed as `2001:db8:0:2::/64 eui-64`, and `no` with
  that form removes it. The link-local address the switch makes itself is not printed.
  `no ip address` leaves the IPv6 lines, `no interface vlan N` removes all.
  **`ipv6 nd ra suppress` is off by default**, printed when on, and accepted
  before IPv6 is on, so the
  switch may send router advertisements once IPv6 is on; none was observed
  either way.
- **Off by default, printed when on:** `loopback-detect enable` (global and
  per port), `ip igmp snooping`, `dhcp snooping`, `port security`.
  Loopback detection timers default to 10 s (packet) and 60 s (recovery).
- **Static MAC entries** are printed with doubled spaces, lower-case hex and
  a lifetime: `mac-address-table static 00-11-22-aa-bb-55 interface ethernet
  1/9  vlan 100  permanent`. Removed with `no mac-address-table static <mac>
  vlan <id>`.
- **A static MAC entry can lag.** A `show running-config` sent straight
  after `mac-address-table static ...` did not contain the entry; a second
  later it did. `fs3900_static_mac` re-reads up to five times, a second
  apart. Nothing else has been seen to lag, but it is the first sign that
  read-after-write is not always immediate on this switch.
- **Mirror sessions** print one source line per direction with the ports
  merged into a list, `monitor session 1 source interface ethernet 1/9,11-12
  rx`, and the destination as `... ethernet 1/10 untagged`. `no monitor
  session N` removes the whole session.
- **Port-channels.** `channel-group N mode auto` (LACP) creates
  port-channel N with its first member and the group goes with its last.
  `channel-group N mode on` (static) fails with `Failed to add ethernet 1/9
  to channel-group N` unless `interface port-channel N` was entered first;
  that creates the group, which then stays when empty until `no interface
  port-channel N`. The two kinds do not mix (`Add interface into dynamic
  Channel-group 5 fail by static mode.`). The `interface port-channel N`
  block is always printed empty (and printed twice); settings made there
  are **printed on the member ports**. `fs3900_interface` with name
  `port-channel N` therefore sends commands to the port-channel and reads
  them back from its first member. `no channel-group` leaves the port with
  the group's VLAN settings but without its description, so the VLAN guard
  still counts those ports as users of the group's VLANs. With live links
  (2026-12-17, 1/9-1/11 and 1/10-1/12 cabled to each other): two static
  groups came up with both members active and spanning tree blocked one
  group as a backup. Two LACP groups exchanged LACPDUs but every member
  stayed `Inactive`: the switch does not aggregate with itself, so LACP
  has **not been tested end to end**: members becoming active against a
  partner device is unseen. The user chose to leave it at that (2026-12-17).
- **Rate limits remember their rate.** `no rate-limit input` turns the limit
  off but keeps the rate, and the config then shows both `rate-limit input
  64000` and `no rate-limit input` (ports 1/27 and 1/28 look like that in
  the saved config). The default rate is 1000000 kbit/s: a limit at that
  rate prints as bare `rate-limit input`, and off at that rate prints
  nothing. The provider reads "off" as 0 and does not tidy the leftover
  line. Only seen on 1G copper; the default on the 10G ports is unknown.
- **Per-port link traps** are on by default and print only when off
  (`no snmp-server enable port-traps link-up-down`).
- **Quoted values.** A free-text value containing a space is printed in
  double quotes (`snmp-server system-location "Lab test"`), though it is
  sent without. The provider strips them when reading.
- **Default-on settings print only when off.** Logging and the Telnet, HTTP
  and HTTPS servers are on with no line in the config; turning one off adds
  `no logging on`, `no service http enable` etc. SSH is the other way
  round: `ip ssh server enable` is printed when on.
- **Syslog servers** are stored as `logging server address <ip> port 514`,
  and the first one also adds a `logging trap` line; both go when the server
  is removed.
- **SNMP communities are printed in clear text** in the running-config. The
  `fs3900_running_config` data source marks its text sensitive for that
  reason. Setting an existing community again changes its access in place;
  `no snmp-server community X` takes no access level, and answers `Failed to
  disable SNMP community` if there is none.
- **SNMP agent.** On by default, with no line; `no snmp-server enable` turns
  it off and is printed as such. Communities stay and can be changed
  meanwhile (2026-12-25).
- **SNMP v3 passwords.** `... v3 auth sha <pw> priv aes128 <pw>` over an
  existing user replaces it in one step, with other protocols or another
  group too. The same password gives the same key every time. One under 8
  characters answers `% Invalid parameter value/range. Type "?" ...`.
- **Login keys** are only in `show public-key user`: `<user>:`, then the
  authorized_keys line broken every 78 characters whatever `terminal width`
  says, each piece followed by a space, the last one by `\r` and a space.
  Accounts without a key are not listed; two keys on one account were not
  seen. Keys are added with `copy tftp|ftp public-key` (asks for the rest) and
  removed with `delete public-key <user>`; neither was run.
- **Hostname is the prompt.** `hostname WORD` "customizes the CLI prompt":
  the prompt becomes `WORD-1#` (unit number appended) at once, and the
  config prints `hostname WORD`. `no hostname` returns to the default
  `Switch-1#`, with no line. The session matches prompts by name, so after
  sending a `hostname` command it accepts any prompt once and relearns the
  name (`run` in `libfs3900/cli/session.go`). It is unrelated to the system
  name in `show system`, which is `lldp system-name`.
- Errors seen: `% Invalid input detected at '^' marker.` (with a caret line),
  `% Invalid parameter value/range input detected at '^' marker.`,
  `Port mode mismatch, port N`, `Warining!Unable to force ...`,
  `Failed to set port mode on ethernet 1/5`,
  `Failed to set PVID on ethernet 1/5`, `67108891:Failed:Delete vlan fail.`
  A command that reports failure may still have changed something
  (`no switchport mode` did), which is why state is always read back.
- More than a few SSH logins in quick succession can be refused
  (`start shell: EOF`); the provider uses one session per run.

Run live on 2026-12-17 with the operator at the console, all as modelled:
`no snmp-server system-location`, `no snmp-server system-contact`, `no lldp
system-name`, `no jumbo frame` (port MTU lines stay), the Telnet and HTTPS
toggles, `fs3900_igmp_snooping`, `no spanning-tree enable` and
`spanning-tree mode stp|mstp|rstp`.

Still assumptions, because they were only configured and read back, never
seen doing their job:

- LACP coming up against a partner device.
- On a link-down port, so no traffic passed: ACLs (IP, MAC, ARP) and their
  bindings, ARP inspection, IP and IPv6 source guard and their bindings,
  voice VLAN, port security, storm control, rate limits, and all per-port
  QoS (trust mode, priority, queues, mapping tables).
- No port in the VLAN: IPv6 on a VLAN interface, router advertisements.
- No multicast flowed: IGMP snooping per-VLAN options, MLD snooping.
- No trigger occurred: DoS protection (no such packet arrived), CPU guard
  and the utilization alarms (the CPU stayed idle), RMON (no alarm fired,
  no event was logged or trapped), loopback detection (no loop), DHCP
  snooping (no DHCP on the test ports).
- The queue map was changed for a few minutes; queueing was not measured.
- MSTP per-port cost and priority changed no topology (link-down port).

The affected resources say so in their descriptions (`configOnlyNote` in
`internal/provider/notes.go`, or their own sentence); keep both in step.

Also assumptions: whether the telnet
client list restricts SSH logins, and what privilege an account gets when
created by its password line alone (the provider always sets it). The fake's
behaviour when a VLAN in use is deleted is invented, and the provider never
lets that happen.

The fake switch imitates all of the above. When something is confirmed or
corrected, update the fake, the provider and this section together.

Connecting to the real switch: the SSH agent holds many keys, so name the one
to use, as the SSH config does with `IdentitiesOnly`:

```
# placeholders; see "Addresses and names" near the top
export FS3900_HOST=203.0.113.4 FS3900_USERNAME=admin
export FS3900_SSH_AGENT_IDENTITY_FILE=~/.ssh/switch_key.pub
```

## Safety

- `203.0.113.4` carries its own management network. A wrong change to an
  uplink or trunk port, VLAN 100, or
  `interface vlan 100` can lock everyone out.
- Against the real switch, run read-only commands (`show ...`) and `tofu plan`
  freely. Get explicit confirmation from the user before any `tofu apply` or
  config-mode command, and before saving to startup-config.
- Try write behaviour first on a spare port (`1/5`–`1/12` are link-down access
  ports with no description) and a scratch VLAN id that is not in use (2000
  and up are free). Capture `show running-config` before and diff it after.
- **A reboot takes about 10 minutes** before the switch answers again
  (observed 2026-12-16). A
  reboot reloads the startup-config, discarding unsaved changes; that is the
  recovery path, so it is slow. The clock is wrong (it restarts in 2023): a known issue, see
  `docs/repo/problems.md`. Do not trust timestamps from the switch.
- Never weaken host key checking to get a connection working, and never write
  credentials into this repo. Use `FS3900_PASSWORD` or the SSH agent.
