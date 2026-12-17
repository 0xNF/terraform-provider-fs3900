# libfs3900

Go library for the command line of an FS S3900 switch, reached over SSH.
It is what the `fs3900` OpenTofu provider in the parent directory is built
on, and has no OpenTofu dependencies of its own.

Written and checked against one S3900-24T4S running FSOS Operation Code
1.7.7 (Loader 1.4, hardware 1.0). Another firmware version may accept or
print commands differently; nothing checks which one is on the other end.

- `cli`: one serialized interactive session (prompt matching, pager, line
  width, confirmation questions, error detection), config-mode batches,
  saving the config, and a parser for `show running-config`.
- `fakeswitch`: an in-process SSH server that imitates the switch's CLI,
  for tests. `cmd/fakeswitch` runs it standalone.
- `cmd/fs3900cli`: run commands on a switch from the shell.

```go
cfg, err := cli.ConfigFromEnv() // FS3900_HOST, FS3900_USERNAME, ...
if err != nil {
	return err
}
cfg.StrictErrors = true // any output from a config command is a failure
c := cli.New(cfg)
defer c.Close()

rc, err := c.RunningConfig(ctx)
if err != nil {
	return err
}
fmt.Println(rc.VLANIDs(), rc.InterfaceNames())

err = c.Configure(ctx, []string{"interface ethernet 1/5"}, []string{"description lab"})
```

The library sends what it is given. It does not know which commands a
change needs, what the defaults are, or which changes cut off management
access: that knowledge is in the provider. How this switch behaves is
recorded in `../AGENTS.md`.

Host keys are checked against `known_hosts` unless told otherwise.
