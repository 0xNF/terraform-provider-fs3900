# Problems

Open problems first; resolved ones are kept with their resolution.

## Open

### Switch clock is wrong (known, pre-existing)
The operator has not been able to get the switch to show the correct date;
after a reboot it restarts in November 2023 (`show calendar` on 2026-12-16:
`Nov  5 08:44:33 2023`). File timestamps in `dir` and log times are therefore
unreliable. Not caused by this project.

Read-only observations, 2026-12-16 (nothing was changed):

- `show ntp`: `NTP Status : Disabled`, last update `Jan 1 1970`. The
  running-config has `ntp server pool.ntp.org` and `ntp server
  time.example.org` but no `ntp client` line; the older saved `startup1.cfg` in
  `../hardware/fs3900_24T4S/` does have `ntp client`.
- `show dns`: `DNS Disabled`, no name servers. The NTP servers are given as
  host names, which the switch cannot resolve in that state.
- `show sntp`: disabled as well.

Untested guess at a fix: enable the NTP client, and either configure DNS or
give the NTP servers by IP address. Also check that the switch's management
VLAN can reach the internet or a local NTP server at all.

### Error detection is a word list

The session treats output as an error when it matches a list of words. The
list has been wrong three times on the real switch: `Port mode mismatch`,
`Warining!Unable to force ...` and `... fail by static mode.` all got through
at first. Each was still caught, because every resource reads back what it
wrote, but with a worse message.

The user's position (2026-12-16): any output from a config command being a
failure "should be the rule going forwards, but needs careful verification
before adopting wholesale".

State (2026-12-17): `strict_errors` is on by default, by the user's decision.
Evidence: about 760 commands in the live logs of 2026-12-16 and every live
cycle of 2026-12-17 (spanning tree mode changes and off/on included, on the
switch with its uplinks carrying traffic) ran with it on without a false
failure. No asynchronous message has been seen in an SSH session. If one
ever appears, the fix is an allow-list; `strict_errors = false` is the way
around it meanwhile.

### "Broken by Administrator." banner
One SSH session opened right after a killed one printed this line before the
usual banner. Cause unknown; harmless so far. The provider's login waits for
the prompt, so an extra banner line does not matter.

### Docs are not a command reference
`cli_configuration_guide.pdf` only has worked examples. Use inline help (`?`)
on the switch to discover syntax; see `progress.md` for the method.

## Resolved

### SSH "host identification has changed" (2026-12-16)
`known_hosts` had ED25519 and ECDSA keys for 203.0.113.4, both matching; the
switch also offers an RSA key with no entry, and the SSH config preferred RSA.
User's SSH config now sets `HostKeyAlgorithms ssh-ed25519`. The provider
avoids the same trap by only negotiating key types present in `known_hosts`.

### SSH login refused (2026-12-16)
The login key was not loaded in the SSH agent. User loaded it; `ssh fs-switch` works.

### Long lines wrap at 80 columns (2026-12-16)
The switch wraps at its own terminal width and ignores the SSH pty size. The
session sends `terminal width 300` and rejoins lines of exactly that width.

### Parser did not match the live VLAN database format (2026-12-16)
Live output has ` VLAN <id> name <x>` and ranges like ` vlan 1036-1047`.
Parser now matches the keyword case-insensitively and expands ranges.

### Wrong native VLAN command (2026-12-16)
Was `switchport native vlan`; the switch uses `switchport trunk native vlan`.

### Agent offers too many keys (2026-12-16)
With many keys in the agent, offering all of them would exhaust the server's
auth attempts. `ssh_agent_identity_file` selects one.

### Writes were unverified on the real switch (2026-12-16)
Now exercised through the provider on scratch objects; see `progress.md`.

### Switch creates VLANs implicitly (2026-12-16)
Referencing an unknown VLAN from a port creates it. `fs3900_interface` checks
the VLAN database first and refuses.

### Mode change resets VLAN settings (2026-12-16)
Caused "inconsistent result after apply". Fixed with `ModifyPlan` and
mode-aware command generation.

### Save needs a file name (2026-12-16)
No default at the prompt. The provider uses the active file from `dir`, or
`file_name`.

### Hybrid mode only half supported; `allowed vlan all` not representable (2026-12-16)
Added `hybrid_untagged_vlans`, `hybrid_tagged_vlans`, hybrid PVID through
`native_vlan`, and `trunk_allowed_all`. All verified live.

### Defaults for absent lines were unconfirmed (2026-12-16)
Confirmed: default mode is hybrid, PVID 1, untagged member of VLAN 1.

### Deleting a VLAN that ports still use (2026-12-16)
Tested by hand; unsafe (see the 1/5 problem above). `fs3900_vlan` now refuses.

### Port 1/5 could not be given an access VLAN (2026-12-16)
Caused by `no vlan 2000` run by hand while 2000 was 1/5's trunk native VLAN.
Every `switchport access vlan` on that port then failed with `Failed to set
PVID`; nothing from the CLI repaired it. Fixed by rebooting the switch
(about 10 minutes), which reloaded the startup-config. `fs3900_vlan` refuses
to delete a VLAN in use, so the provider cannot cause this.

### `fs3900_save_config` not exercised as a resource (2026-12-16)
Tested live after the reboot; works on create and on trigger change.
