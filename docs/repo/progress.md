# Progress

Newest entries at the bottom. Dates are absolute.

## 2026-12-16: initial build (offline)

- Wrote the `AGENTS.md` concept doc.
- Built provider `nf/fs3900`: resources `fs3900_vlan`, `fs3900_interface`,
  `fs3900_save_config`; data source `fs3900_running_config`.
- Built `internal/fakeswitch` (SSH server imitating the CLI, seeded from the
  saved `startup1.cfg`) and `e2e_fake.sh`.
- `go test ./...` passes; `./e2e_fake.sh` passes (apply, no-op plan, update,
  rejected command, destroy) with real `tofu` 1.13.11.
- No live access at this point: login to `fs-switch` was refused.

## 2026-12-16: live access, read-only findings

`ssh fs-switch` now works (user loaded the key). Firmware: Operation Code
1.7.7, Loader 1.4, hardware 1.0, 28 ports. Prompt `Switch-1#`, lands directly
in privileged mode.

Read-only captures (`show running-config`, `show startup-config`):

- Running-config and startup-config were identical before any testing.
- `terminal length 0` is accepted.
- `show running-config` starts with `Building running configuration. Please wait...`.
- VLAN database lines are indented and upper-case: ` VLAN 100 name Infra`.
  The saved `startup1.cfg` has them lower-case and unindented.
- VLANs without a name are printed as a range: ` vlan 1036-1047`.
- Native VLAN syntax is `switchport trunk native vlan <id>`, not
  `switchport native vlan <id>` as assumed.
- Trunk lists can include VLAN 1 explicitly (`add 1,1016,...`).
- Interface blocks contain a line that is a single space plus an extra CR.
- Extra per-port lines exist that the provider ignores: `capabilities 100full`,
  `rate-limit input ...`, `no snmp-server enable port-traps link-up-down`.
- Long lines are wrapped by the terminal at 80 columns in an 80-column PTY
  (`...1064,12` / `55`). Whether a wider PTY request avoids this is open.

## 2026-12-16: inline help, provider against the live switch (read-only)

Method: typed `<partial command> ?` in each mode, erased the line with
backspaces, never pressed Enter on a partial. Nothing was changed.

Confirmed to exist (help only, not executed):

- `vlan database`: `vlan <id> [name <x>] [state ...] [monitor]`, `no vlan <id>`,
  `no vlan <id> name`, `end`, `exit`.
- Interface: `description LINE`, `switchport mode access|hybrid|trunk`,
  `switchport access vlan`, `switchport trunk native vlan`,
  `switchport trunk allowed vlan add|remove|all`, `switchport mtu <1500-9216>`,
  `negotiation`, `power-save`, `shutdown`, and `no` forms of all of them.
- Hybrid mode has separate commands: `switchport hybrid allowed vlan`,
  `switchport hybrid pvid`. Not modelled by the provider.
- `terminal width <80-300>`, `terminal length 0|<24-200>`.
- Syntax errors print a caret line, then `% Invalid input detected at '^' marker.`

Provider run against the live switch, read-only:

- `tofu plan` on `examples/basic` works: 27 VLANs, 30 interface blocks.
- Auth: the agent holds many keys; the switch accepts `switch_key`.
  Added `ssh_agent_identity_file` so only that key is offered.
- Found the switch wraps output at 80 columns regardless of pty size. Fixed by
  sending `terminal width 300` at login, plus rejoining lines that are exactly
  the terminal width. Verified live: the 1/26 trunk list now parses whole.
- Added `cmd/fs3900cli` (same session code as the provider) for checks like
  this, and `internal/cli/testdata/running_live.cfg` (live format fixture).

Code changes from live findings: parser accepts upper-case `VLAN` and id
ranges; native VLAN command is `switchport trunk native vlan`; fake switch
prints the live format, wraps at 80 columns, and accepts `terminal width`.

State of the switch: unchanged. Baseline `show running-config` captured before
any write attempt (371 lines); running-config equals startup-config.

## 2026-12-16: first live write attempt, not executed

Planned test: `tofu apply` creating scratch VLAN 2000 and setting description,
mode, VLANs, MTU on link-down ports 1/5 and 1/6, no save to flash, then revert
and diff against the baseline. The session's permission check blocked the
command, so no write command has run on the switch yet.

## 2026-12-16: live write tests through the provider

The user ran the first blocked `tofu apply` themselves; later steps ran from
the session. Scope: scratch VLAN 2000, ports 1/5 and 1/6 (link down).

1. Create: VLAN 2000 `Scratch`; 1/5 description + access VLAN 2000 +
   `no power-save`; 1/6 description + MTU 9014 + trunk + allowed
   1016,1032,2000. All commands silent, read-back matched, next plan empty.
   Observed: 1/6 kept its PVID as `switchport trunk native vlan 100`, and
   the switch printed `switchport trunk allowed vlan remove 1` by itself.
2. Update: `vlan 2000 name Renamed` renames in place; trunk `add 1033` then
   `remove 1032,2000`. Worked.
3. Error test, trunk VLAN 3000 (nonexistent): **no error**; the switch created
   VLAN 3000. Same for `switchport access vlan 3001`. Added a provider check
   that referenced VLANs exist. `switchport mtu 99999` is rejected with
   `% Invalid parameter value/range input detected at '^' marker.` and the
   provider reports it.
4. Revert, first try: `no description`, `no switchport mtu`, `power-save`,
   `switchport mode access`, `switchport access vlan 100` worked. Two bugs:
   - `switchport trunk allowed vlan remove ...` after leaving trunk mode
     printed `Port mode mismatch, port 6`, not recognised as an error.
   - OpenTofu: "inconsistent result", `native_vlan` planned 100, read 1,
     because the mode change reset it.
   Fixed: `mismatch` is an error word; trunk/access commands only sent in the
   matching mode; `ModifyPlan` unknowns unset VLAN attributes on mode change;
   configs that set VLAN attributes for the wrong mode are rejected.
5. Repeated access→trunk→access with the fix: clean, next plan empty.
6. `tofu destroy`: `no vlan 2000` worked. Removed 3000/3001 with
   `fs3900cli`. `no vlan 3002` (never existed) was silently accepted.
7. Running-config diffed against the baseline: identical.
8. Save: Enter at `Startup configuration file name:` gives
   `Invalid file name.` (nothing saved). `dir` shows the active file is
   `fs_s3900_startup1.cfg`. Save now answers with the active file; ran it
   while running == startup. Output: `Flash programming started.` /
   `Flash programming completed.` / `Success.`; file size unchanged (5237).

End state of the switch: running-config and startup-config identical to the
pre-test baseline. Only the modified time of `fs_s3900_startup1.cfg` changed.

Other files on flash, untouched: `Factory_Default_Config.cfg`,
`fs_s3900_startup_ea5ab.cfg`, `with_1-23_vlan_100.cfg`.

## 2026-12-16: second round of live tests (native VLAN, hybrid, allow-all, VLAN deletion)

Scope again ports 1/5, 1/6 (link down), scratch VLANs 2000/2001.

1. `shutdown`, `no negotiation`, `switchport mode hybrid`,
   `switchport trunk native vlan 2000`: all accepted silently.
2. Found: hybrid is the default mode (no mode line printed). Hybrid lines are
   `switchport hybrid pvid N`, `... allowed vlan add <list> untagged|tagged`,
   `... remove <list>`. Untagged VLAN 1 is an implicit default member.
3. Found: a trunk never lists its native VLAN, removing the native VLAN is a
   silent no-op, and changing native VLAN leaves the old one as tagged member.
   This caused "inconsistent result" (planned {2000}, read {100}).
   Reworked `fs3900_interface`: one PVID per port; `trunk_allowed_vlans` =
   tagged only; two-step apply with a re-read; new `hybrid_untagged_vlans`,
   `hybrid_tagged_vlans`; `native_vlan` doubles as hybrid PVID.
   Verified live: trunk with explicit native + exact list (leftover 100
   removed), hybrid with PVID/untagged/tagged, then swapping tagged and
   untagged. Plans empty afterwards.
4. `switchport trunk allowed vlan all` prints literally; add/remove ignored
   while on; `no switchport trunk allowed vlan` resets to VLAN 1. Added
   `trunk_allowed_all`; verified on and off live through tofu.
5. VLAN deletion while in use, by hand with `fs3900cli`:
   - `no vlan 2001` (1/5 tagged, 1/6 PVID): refused,
     `67108891:Failed:Delete vlan fail.`
   - `no vlan 2000` (1/5 native, 1/6 tagged): **accepted**. 1/5 still showed
     `switchport trunk native vlan 2000`.
   - `no switchport mode` on 1/5: printed `Failed to set port mode on
     ethernet 1/5` but the port did become hybrid.
6. Restoring: 1/6 restored fine. **1/5 could not be restored**: every
   `switchport access vlan <any>` answers `Failed to set PVID on ethernet 1/5`.
   Tried: recreating VLAN 2000 first; `no switchport access vlan`; cycling
   through hybrid (PVID 100 + untagged 100 accepted there) and trunk (native
   100 accepted there); each return to access mode reset the PVID to 1 and
   the failure persisted. Same command works on 1/7. `show vlan` lists 1/5 as
   member of no VLAN. Stopped here: the likely fix is a reboot.
7. Added: `fs3900_vlan` refuses to delete a VLAN that any interface refers
   to (`RunningConfig.VLANUsers`). The fake e2e covers refusal and the
   detach-then-destroy path.

End state of the switch (2026-12-16):

- startup-config: identical to the pre-test baseline.
- running-config: differs from baseline by one line. `interface ethernet 1/5`
  lacks `switchport access vlan 100` (port is access mode, VLAN 1, in no
  VLAN's member list, admin up, link down). Scratch VLANs removed.
- A reboot would reload the baseline; not done.

Not done live because of the stop: `tofu import`, and `fs3900_save_config`
as a resource (saving now would write the 1/5 difference to flash).

## 2026-12-16: whole-switch import, wider fake coverage

- Added `fs3900cli -hcl`: generates import blocks and resources for every
  VLAN and Ethernet port from the running-config (`cmd/fs3900cli/hcl.go`).
- Live, read-only on the switch: `tofu plan` on the generated HCL reported
  `55 to import, 0 to add, 0 to change, 0 to destroy`; `tofu apply` imported
  all 55 into local state; the next plan reported no changes. Commands sent
  during the import: `terminal length 0`, `terminal width 300`, one
  `show running-config`. The generated HCL reflects port 1/5 in its broken
  state (access mode, no access VLAN), so regenerate after the switch is
  rebooted. The working copy was in the session scratchpad and is not kept.
- `fs3900_interface` now sends the access VLAN / native VLAN / PVID whenever
  the mode changes, not only when the value differs, because a return to
  access mode was seen to reset the PVID.
- `examples/fake` and `e2e_fake.sh` now also cover a hybrid port, a trunk
  with allow-all toggled off and on, generated-HCL import of the whole fake
  switch (plan must be imports only), refusal to destroy a VLAN in use, and
  the detach-then-destroy path.
- Read-only look at logging: syslog enabled, RAM history at level debugging,
  flash at level errors. Does not settle whether notices are printed into
  SSH sessions.

## 2026-12-16: after the reboot

- The operator rebooted the switch. **A reboot takes about 10 minutes** until
  it is reachable again. The file timestamps afterwards show the clock
  restarting in 2023 (no battery-backed clock; NTP corrects it later).
- Running-config after the reboot is byte-identical to the original
  baseline. Port 1/5 is back in VLAN 100, and `switchport access vlan` works
  on it again (set to 1016 and back to 100, both silent). The reboot was the
  fix for the stuck port.
- `fs3900_save_config` tested live as a resource while running == startup:
  create saved to `fs_s3900_startup1.cfg`, the next plan was empty, and
  changing `triggers` saved again. Startup-config content unchanged.
- End state: running-config and startup-config both identical to the
  baseline; no scratch objects on the switch.
- Code and notes committed on branch `live-verification` (2 commits); the
  notes from this entry onwards are not committed yet.

## 2026-12-16: coverage decisions, generic `fs3900_config_lines`

- User decisions on scope recorded in `goals.md`: build order, future work,
  and the intentionally unsupported list.
- Parser: `RunningConfig.Global` and `.Sections` hold every top-level line
  and every block's lines, so any context can be read generically.
- New resource `fs3900_config_lines` (context, ordered lines, per-line undo).
  Fake stores a set of real-looking global and per-port lines verbatim;
  `examples/fake` and `e2e_fake.sh` cover create, update and destroy.
- Live test (global config and link-down port 1/9), config identical to the
  baseline afterwards:
  - `ntp server 192.0.2.1` added silently and printed back; update sent
    `no ntp server 192.0.2.1` then `ntp server 192.0.2.2`; destroy removed
    it. `no ntp server <ip>` confirmed as the removal form.
  - `capabilities 100full` on 1/9 was accepted silently but is **not
    printed** in the running-config for that port (it is printed on SFP
    ports 1/27-1/28). The resource reported "Lines not found in the
    running-config after apply" as designed. Nothing to clean up: the line
    never appeared.

## 2026-12-16: first typed global resources

- `internal/provider/global_settings.go`: table-driven singleton resources.
  `fs3900_time`, `fs3900_dns`, `fs3900_system`. `fs3900cli -hcl` emits them
  with import blocks; the fake e2e import step covers that.
- Learned the printed forms by applying test values with `fs3900cli -global`
  and diffing the running-config, reverting each (see `AGENTS.md`).
- Live through tofu: test values for all three resources applied, plan empty,
  reverted, running-config identical to the baseline.
- Found live: multi-word values are printed in double quotes. First apply
  failed with "inconsistent result" (`Lab test` vs `"Lab test"`); fixed by
  unquoting on read and forbidding quotes in values. Re-verified live.
- Found by help: `hostname` changes the CLI prompt. Deferred until the
  session can relearn its prompt.
- NTP was enabled for under a minute during the test with the real host-name
  servers plus an unreachable test server; DNS lookup was enabled with an
  unreachable name server. The switch clock did not change.

## 2026-12-16: logging, services, SNMP communities

- New: `fs3900_logging`, `fs3900_services` (both table-driven singletons,
  with a new "default-on" field kind) and `fs3900_snmp_community`.
- `fs3900_services` refuses `ssh = false`: the provider itself depends on
  SSH. Verified live that the refusal happens before any command is sent.
- Printed forms learned live and reverted: see "Default-on settings" and
  "Syslog servers" in `AGENTS.md`.
- Live through tofu: syslog server 192.0.2.9, HTTP off, community `tofutest`
  created; plan empty; reverted; running-config identical to baseline. The
  web UI over HTTP was off for well under a minute.
- `fs3900cli -hcl` now emits the five singletons; SNMP communities are
  counted in a comment but not written (they are secrets). Read-only plan
  against the real switch: 60 to import, nothing to change.

## 2026-12-16: port speed/duplex and flow control

- `fs3900_interface` gained `speed_duplex` and `flow_control`. Verified live
  on link-down port 1/9: forced 10half with flow control, empty plan,
  reverted, running-config identical to baseline.
- `speed-duplex 100full` is accepted and not printed (copper default), which
  is why `capabilities 100full`-style "accepted but invisible" also happens
  here; the attribute uses "" for the default.
- `speed-duplex 1000full` on copper: `Warining!Unable to force full-duplex
  1000m for copper interface, ethernet 1/9`. Added `unable`, `warining`,
  `warning` to the error words. More evidence for the strict rule: this is
  the second failure message without `%` that the word list missed at first.
- A fourth quick login in a row was refused again (`start shell: EOF`);
  probes now sleep 3 s between logins.

## 2026-12-16: hostname

- `hostname tofu-test` gives the prompt `tofu-test-1#` and a `hostname
  tofu-test` line; `no hostname` gives back `Switch-1#` (the default, which
  is why the baseline config has no hostname line).
- The session relearns the prompt after any `hostname` command. Unit test
  against the fake, and live through `fs3900_system` (set, empty plan,
  cleared, baseline identical).

## 2026-12-16: rate limits, storm control, link traps

- `fs3900_interface` gained `rate_limit_input`, `rate_limit_output`,
  `link_traps`, `storm_control_broadcast|multicast|unknown_unicast`.
- Verified live on port 1/9: set, empty plan, cleared, empty plan.
- Rate limits keep their rate when turned off (see `AGENTS.md`). After the
  test 1/9 showed `rate-limit input 64000` / `no rate-limit input`; put back
  to the baseline by hand with `rate-limit input 1000000`, `no rate-limit
  input`. Running-config identical to baseline afterwards.

## 2026-12-16: link aggregation

- User confirmed: spanning tree is enabled in RSTP mode (the default, hence
  no line in the config), and global settings may be configured live.
- Probed on link-down ports 1/9 and 1/10; behaviour is in `AGENTS.md`
  ("Port-channels"). The CLI guide's static example (create the
  port-channel first) matched; its note "Group 1 does no exist." was not
  reproduced.
- New `fs3900_port_channel`; `fs3900_interface` accepts `port-channel N`.
- Live through tofu: static group 6 with both ports, trunk settings on the
  port-channel (native 100, tagged scratch VLAN 2000), empty plan; dropped a
  member; replaced by an LACP group. After the replace the plan wanted the
  description back (leaving a group drops it), one more apply settled it.
  Destroy removed the group; the VLAN guard then refused to delete VLAN 2000
  until the two ports were moved back to access VLAN 100 by hand.
  Running-config identical to baseline at the end.
- Error words: `Add interface into dynamic Channel-group 5 fail by static
  mode.` was not caught; the pattern is now `fail(ed|ure|s)?`. Third miss of
  the word list.

## 2026-12-16: spanning tree

- `show spanning-tree`: RSTP, enabled, this switch is root (root id = bridge
  id, priority 32768). Lowering the priority and changing timers was
  therefore safe to try live; done and reverted.
- New `fs3900_spanning_tree` (table-driven, new "number with default" field
  kind) and `stp_edge_port`, `stp_bpdu_guard`, `stp_root_guard` on
  `fs3900_interface`. Live through tofu on the bridge and ports 1/9, 1/10:
  set, empty plan, reverted, baseline identical.
- Not run live on purpose: STP mode change and disabling STP (see
  `AGENTS.md`, "Still assumptions").

## 2026-12-16: remaining common L2 features

- New: `fs3900_loopback_detection`, `fs3900_igmp_snooping`,
  `fs3900_dhcp_snooping` (table singletons), `fs3900_static_mac`,
  `fs3900_mirror_session`; `fs3900_interface` gained `port_security`,
  `port_security_max_mac`, `port_security_action`, `loopback_detection`.
- Live through tofu on ports 1/9-1/12: all set, empty plan, reverted,
  baseline identical. IGMP snooping was only toggled by hand, on for a few
  seconds, because it changes how multicast is forwarded.
- Found live: a mirror session with two sources failed with "inconsistent
  result"; the switch merges sources into `ethernet 1/9,11 rx`. Added
  `cli.ParsePortList`, fixed, re-verified with three sources.
- Not modelled: DHCP snooping per VLAN and trusted ports, IGMP snooping
  beyond the switch, loopback detection action/trap, ACLs.

## 2026-12-16: static routes and VLAN interface addresses

- First two resources of the lockout-capable group: `fs3900_static_route`
  and `fs3900_vlan_interface`, with guards (see `AGENTS.md`).
- Live, scratch objects only: VLAN 2000, address 192.0.2.1 then 192.0.2.9,
  route 198.51.100.0/24 via 192.0.2.2; created, empty plan, changed,
  destroyed; baseline identical.
- A live run that also imported `interface vlan 100` and the default route
  and then ran `tofu destroy` to see the guards refuse was blocked by the
  permission system and not attempted again. The guards are covered by
  `e2e_fake.sh` instead (the fake's VLAN 100 gets 127.0.0.1, the address the
  fake is reached at).
- `fs3900cli -hcl` against the real switch, plan only: 66 to import, nothing
  to change (now includes `interface vlan 100`, the default route and the
  new singletons).

## 2026-12-16: access lists

- New `fs3900_acl`. Live with unbound test lists: a rule written `tcp` was
  refused with the printed form (`TCP`) and the half-made list removed;
  written as printed it applied with an empty plan after; inserting a rule
  in the middle emptied and refilled the list in order; destroy removed
  both lists; baseline identical.
- A change of rules leaves the list empty for a moment. That matters once
  lists are bound to ports, which is not supported yet.

## 2026-12-16: strict error detection as an option; a lagging read

- Counted today's live debug logs (50 files, about 760 commands): the only
  output from a config command that the word list did not flag was a real
  error (`Port mode mismatch`, before `mismatch` was added). No successful
  command printed anything.
- Added provider option `strict_errors` / `FS3900_STRICT_ERRORS`, off by
  default. With it on: `e2e_fake.sh` passes; live cycles of the spanning
  tree, L2 and port-settings test modules on ports 1/9-1/12 passed with no
  false failure.
- During those runs `fs3900_static_mac` failed with "missing after apply"
  although the entry was on the switch: the read sent right after the
  command did not show it yet. The first run of the same module earlier had
  passed only because another resource's commands ran in between. The
  failed create left an entry the state did not know about; removed by hand.
  Fixed with a re-read loop (one extra read was enough when re-run).
  Baseline identical afterwards.

## 2026-12-17: the lockout-capable tests, with the operator at the console

Running-config before: identical to the 2026-12-16 baseline. After: the
baseline plus NTP (see below). Nothing saved to startup-config.

- `strict_errors` is now the default.
- Removal forms run through tofu, all as assumed: location, contact, LLDP
  system name cleared; Telnet on, HTTPS off; IGMP snooping on; jumbo frame
  off and on again (the `switchport mtu 9014` lines on 1/25-1/28 stayed).
- ACL binding probed and added to `fs3900_interface` (`ip_acl_in`,
  `ip_acl_out`); cycle on port 1/9 passed.
- NTP: `ntp client` plus servers by IP address fixed the clock at once
  (`Dec 17 02:07 2026 UTC`). The names never worked because DNS lookup is
  off. The first apply failed with `Fail to set NTP server`: the switch
  holds three servers and the provider added before removing. Lists are now
  diffed remove-first. **Left in the running-config:** `ntp client` and
  two servers by IP address in place of the two names.
- New: `fs3900_user`, `fs3900_management_filter`,
  `fs3900_management_address`. Full cycle passed (user `tftest` with a
  random hash nobody has the password for; filters on documentation
  ranges; out-of-band address .1 -> .2 -> .1).
- A change to `management telnet-client` closes the SSH session that sends
  it. Added `Client.ConfigureDropping`, which reconnects and lets the
  resource read back.
- Guards run live: change and destroy of `interface vlan 100`'s address,
  destroy of the default route, change and delete of the login account. Five
  refusals, no `configure terminal` in the debug log.
- Spanning tree: stp, mstp, rstp, off, on. First attempt hung for the 180 s
  timeout three times: leaving MSTP asks `Continue <y/n>?`. Each failed
  apply also carried `spanning-tree mode rstp`, so off/on were applied but
  the run still ended in error; answered `y` by hand to get back to RSTP.
  The session now answers such questions (yes for an allow-list, no
  otherwise). Second run passed every step in 8 to 15 s with no loss of the
  management path.
- LACP with 1/9-1/11 and 1/10-1/12 cabled by the operator: ports moved to
  VLAN 2000, groups 5 and 6 created through tofu. LACPDUs sent and received
  on all four ports, all members `Inactive`, groups down: no aggregation
  with itself. Recreated as static: both groups up, two active members
  each, group 6 blocked by spanning tree. Torn down, baseline restored.
  All of it under strict mode with links up, no unexpected output.
- User password hash is unsalted MD5 of the password (checked with a
  random password on a throwaway account).
- Commits: signing needs the YubiKey, which was not loaded; the day's work
  is uncommitted in the working tree.

### Later the same day: gaps in existing features

All probed by hand first, then run as tofu cycles on port 1/9 and scratch
VLANs 2000-2002 (apply, empty plan, change, destroy); baseline restored.

- `fs3900_interface`: `stp_enabled`, `stp_path_cost`, `stp_port_priority`,
  `stp_link_type`, `lldp`, `dhcp_snooping_trust`,
  `dhcp_snooping_max_clients`, `mac_acl_in`, `mac_acl_out`.
- `fs3900_dhcp_snooping.vlans`, `fs3900_igmp_snooping.version` and
  `.vlans`, new `fs3900_lldp`, new `fs3900_snmp_trap_target`.
- `fs3900_acl` type `mac`.
- New `fs3900_mst_configuration` and `fs3900_mst_instance`; the switch was
  in MSTP mode for about two minutes in total, with no loss of the
  management path.
- `fs3900_static_mac` import (`mac/vlan`); run against the fake only.
- `fs3900cli -hcl` emits static MACs, LLDP, MSTP, snooping VLANs.
- SNMP v3 view, group and user; per-port `lldp_notification`,
  `lldp_tlvs_disabled`, `capabilities_enabled`, `capabilities_disabled`.
  Cycles passed live. One failure on the way: re-enabling `med ext-power`
  is refused on this switch; the provider no longer sends it.
- Left in this group: IGMP querier and per-VLAN options, per-port MSTP
  instance cost and priority, IPv6 management filter ranges.

### Evening: the last three gaps

- IGMP: inline help, then every option set and removed by hand on VLAN
  2000 with snooping on. The querier puzzle from earlier: it is on by
  default, so switching it on prints nothing; off prints `no ip igmp
  snooping querier`. Same for discard-unknown. `fs3900_igmp_snooping` got
  nine more arguments; new `fs3900_igmp_snooping_vlan`, built from the
  global settings table with a key. Left out: `priority`,
  `mrouter-forward-mode`, `fast-leave by-host-ip`.
- MSTP per port: `spanning-tree instance N path-cost|port-priority`, new
  `fs3900_mst_port`. MSTP mode twice, about a minute each, management path
  unaffected. One login was refused (`start shell: EOF`) after many quick
  ones; waiting 15 s cleared it.
- IPv6 management filters: there are none. `management *-client` takes
  IPv4 only; `management ipv6` is the out-of-band port's address.
- Tofu cycle live (apply, empty plan, update, MSTP in and out, reset,
  destroy): all as modelled, running-config identical to the baseline
  afterwards. Import of `fs3900_mst_port` and
  `fs3900_igmp_snooping_vlan` is checked against the fake only
  (`e2e_fake.sh`, import plan taken in MSTP mode: 71 imports, no changes);
  on the real switch their read path ran, the import id parsing did not.
- Later, on the real switch: the import plan with `fs3900_mst_port` and
  `fs3900_igmp_snooping_vlan` present read 73 to import, nothing to
  change. `priority`, `mrouter-forward-mode dynamic` and `fast-leave
  by-host-ip` applied through `fs3900_config_lines` with an empty plan
  after; removing them failed until each had an `undo` entry (the `no`
  form takes no value). Destroying `fs3900_mst_port` failed: the switch
  refuses `no ... path-cost` on a port outside the instance's VLANs
  (`Failed to set MSTP cost on ethernet 1/9`; confirmed by moving the port
  into the VLAN, after which it worked). Delete now warns instead; rerun
  live, baseline restored. The first import attempt used a stale
  `fs3900cli` build in the scratchpad and silently lacked the new
  resources: rebuild before generating.
- Night: first five of the future-work features. Inline help, then every
  command by hand on VLAN 2000 / port 1/9, then a tofu cycle (apply, empty
  plan, update, reset, destroy), baseline restored. New:
  `fs3900_mld_snooping`, `fs3900_mld_snooping_vlan`, `fs3900_voice_vlan`,
  `fs3900_arp_inspection`, `fs3900_ip_source_binding`, twelve arguments on
  `fs3900_interface` (`internal/provider/interface_extras.go`, parsed in
  `internal/cli/portextras.go`). MLD snooping was globally on for under a
  minute; nothing else touched live traffic. One failure in the cycle was
  my test config (hybrid port with PVID 2000 but not a member of it, so
  the MLD router port was refused). Parser fix: indented global MLD lines.
  Import of the new resources is checked against the fake only.
- Import of the five features' resources run on the real switch after
  the user asked for it: 75 to import, nothing to change.
- DoS protection, CPU guard, utilization alarms, RMON: probed, built, tofu
  cycle and import plan on the real switch (79 to import, nothing to
  change, the RMON event added by hand because the generator only counts
  events). **Incident while probing RMON by hand:** test indexes 1, 2 and
  5-7 collided with built-in entries nobody had told us about; deleting
  them left `no rmon ...` lines on ports 1/3-1/6 and globally. Restored by
  re-sending the built-in definitions read from untouched entries; the
  running-config diff against the baseline is empty again. The history
  samples of entries 5-7 and alarm state of 1-2 were reset by this.
- Moved out of `fs3900_config_lines` on the user's go-ahead: ARP access
  lists (`fs3900_acl` type `arp`) and filters, ARP log buffer, source
  guard table and limits, IPv6 source guard and bindings (live cycle g9,
  import 77, nothing to change); then the QoS mapping tables and
  `fs3900_qos_queue_map` (live cycle g10, import 75, nothing to change).
  Each cycle: apply, empty plan, import plan from generated HCL, update,
  reset, destroy, empty diff against the baseline. Findings: drop
  precedence 2 is silently ignored; default-valued map entries are not
  printed; `qos map phb-queue` is printed indented though global.
- Earlier state of knowledge, superseded by the entry above: `ip igmp snooping priority N` and
  `mrouter-forward-mode dynamic` were set and removed by hand on the real
  switch and print as typed, so `fs3900_config_lines` should carry them,
  but that was not run. `fast-leave by-host-ip` was only seen in inline
  help and never sent.
- Firmware statement added to AGENTS.md, the provider description and
  `fs3900cli -h` (`cli.TestedFirmware`), at the user's request.
- User decisions: NTP servers stay; do not save the running-config, it is
  tracked elsewhere.
- Split into two Go modules at the user's request: `libfs3900/` (session,
  parser, fake switch, `fs3900cli`; depends on `golang.org/x/crypto` only)
  and the provider at the root, which consumes it through a `replace`
  line; `go.work` joins them. `internal/cli` and `internal/fakeswitch`
  became `libfs3900/cli` and `libfs3900/fakeswitch`. The HCL generator,
  which knows the provider's resource names, left `fs3900cli -hcl` and is
  now the provider-side command `fs3900hcl`. New: `cli.ConfigFromEnv`. No
  behaviour changed. Earlier entries name the old paths.
- Module paths settled as `github.com/0xNF/terraform-provider-fs3900` and
  `.../libfs3900`. Library tagged `libfs3900/v0.1.0`; the provider requires
  that version and the `replace` line is gone. Checksums were taken from
  this checkout (not yet pushed) by redirecting the GitHub URL to it.
- Provider source address changed from `nf/fs3900` to `0xNF/fs3900` to
  match the repository. OpenTofu prints it in lower case (`0xnf/fs3900`)
  and accepts either spelling. Fake e2e passes; real-switch import plan
  still 75 to import, nothing to change.
- Repository made public-safe at the user's request: MIT licence added;
  the management network, host alias, login name, key file, and the VLAN
  names, port descriptions, host names and NTP servers in the fixtures
  replaced with placeholders (see the note near the top of `AGENTS.md`).
  `examples/dev.tfrc` is now untracked, with a tracked `.example`.
  Earlier entries were rewritten with the same placeholders.
- Packaging: `.goreleaser.yml`, `terraform-registry-manifest.json`, and
  workflows `test.yml` (vet, unit tests, tagged-library build, fake e2e)
  and `release.yml` (GoReleaser on a `v*` tag, GPG-signed checksums).
  Checked locally: `goreleaser check` and an unsigned snapshot release
  (13 zips, manifest in the checksum file). The workflows themselves have
  not run on GitHub yet, and no signing key exists yet.
- Registry docs (2026-12-24): `gen_docs.sh` generates them with
  tfplugindocs 0.25.0; the 36 schema attributes without a description got
  one, and the ACL import help now names `arp/NAME`, which already worked.
  Every resource example was applied to the fake switch, gave an empty
  second plan and, where importable, was imported again by its documented
  id without a diff. The real switch was not involved.
- Library `v0.1.1` (2026-12-24) replaces `v0.1.0`, which is retracted: the
  Go module proxy had already stored an earlier copy under that number.

## 2026-12-25: SNMP as a whole, login keys, login errors

- Inline help and a probe by hand with scratch names on the real switch, then
  `libfs3900` v0.1.2: `LoginKeys`, `Redact`, the keys offered in a refused
  login's error. Bug found on the way: a line ending in `\r` and a space was
  dropped, which cut the last piece off every key in `show public-key user`.
- Another one: a rejected community command showed the community in the
  error. Errors and logs are now redacted, and validators no longer print
  secrets.
- New: `fs3900_snmp_communities`, `snmp` in `fs3900_services`, write-only
  passwords on `fs3900_snmp_user`, data source `fs3900_login_keys`,
  `e2e_snmp.sh`. `fs3900_snmp_user` no longer removes a user before changing
  it; one command replaces it.
- Live tofu cycle: import with the existing communities declared (nothing to
  change) and with empty sets (plan only: both counts `1 -> 0`, no string
  shown); a scratch community added, moved to read/write, removed; agent off
  and on; v3 user created, other group, new password, encryption removed,
  drift made by hand noticed and undone, import; login keys listed. Every
  second plan was empty, and the running-config equals the baseline. Nothing
  was saved to startup-config.

## 2026-12-26: IPv6 addresses on a VLAN interface

- Requested by the deployment. Two probes by hand on scratch VLAN 2000, without
  ports, on the real switch; findings in `AGENTS.md`. Running-config equal to
  the baseline after each; nothing saved.
- New: `fs3900_vlan_interface_ipv6`, `e2e_ipv6.sh`. The provider reads the
  lines itself, so no library release is needed; the fake learned them.
- Fixed on the way: destroying `fs3900_vlan_interface` sent `no interface
  vlan N`, which removes the VLAN's IPv6 addresses too, and its guard only
  knew the IPv4 one. It now sends `no ip address`, and removes the interface
  only when nothing is left on it.
- `e2e_fake.sh` runs as three parallel parts.
- Live tofu cycle on VLAN 2000: create, empty plan with another spelling in
  the config, import plan of the whole switch (78 to import, nothing to
  change), addresses added by hand (global, EUI-64, link-local) shown and
  removed, another address in the same subnet, IPv4 address removed with the
  IPv6 one staying, destroy. Running-config equal to the baseline; nothing
  saved. The guard for a session over IPv6 has only unit tests: the switch has
  no IPv6 address to connect to yet.
