// Command fs3900hcl prints HCL for this provider describing a switch as it
// is configured now: an import block and a resource for every VLAN, port
// and switch-wide setting the provider has a resource for. It only reads
// (`show running-config`).
//
//	fs3900hcl > switch.tf
//
// Connection settings come from the provider's FS3900_* environment
// variables.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

func main() {
	verbose := flag.Bool("v", false, "log every command and response to stderr")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s [flags] > switch.tf\n\n"+
			"Prints import blocks and resources for the fs3900 OpenTofu provider that\n"+
			"describe an FS S3900 switch as it is configured now. Read-only. Connects\n"+
			"as the FS3900_* environment variables say.\n"+
			"Written and checked against an S3900-24T4S running %s;\n"+
			"another firmware version may accept or print commands differently.\n\n", os.Args[0], cli.TestedFirmware)
		flag.PrintDefaults()
	}
	flag.Parse()

	cfg, err := cli.ConfigFromEnv()
	check(err)
	if *verbose {
		cfg.Logf = func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }
	}
	c := cli.New(cfg)
	defer c.Close()
	rc, err := c.RunningConfig(context.Background())
	check(err)
	fmt.Print(generateHCL(rc))
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
