// Command fs3900cli runs CLI commands on the switch through libfs3900's
// session code. It exists to check how the real switch behaves.
//
//	fs3900cli show version                      exec-mode command
//	fs3900cli -parse                            summary of the parsed running-config
//	fs3900cli -configure "interface ethernet 1/5" "description x"
//	fs3900cli -save [file]                      copy running-config startup-config (default: active file)
//
// Connection settings come from the FS3900_* environment variables
// (cli.ConfigFromEnv). The OpenTofu provider's fs3900hcl command turns the
// running-config into HCL.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

func main() {
	configure := flag.String("configure", "", "config sub-contexts separated by ';' (may be empty with -global); remaining args are commands")
	global := flag.Bool("global", false, "run the argument commands in global config mode")
	save := flag.Bool("save", false, "copy running-config startup-config")
	parse := flag.Bool("parse", false, "print a summary of the parsed running-config")
	verbose := flag.Bool("v", false, "log every command and response to stderr")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s [flags] [command...]\n\n"+
			"Runs CLI commands on an FS S3900 switch through libfs3900's session code,\n"+
			"connecting as the FS3900_* environment variables say.\n"+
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
	ctx := context.Background()

	switch {
	case *save:
		check(c.SaveConfig(ctx, flag.Arg(0)))
		fmt.Println("saved")
	case *parse:
		rc, err := c.RunningConfig(ctx)
		check(err)
		for _, id := range rc.VLANIDs() {
			fmt.Printf("vlan %d %q\n", id, rc.VLANs[int(id)].Name)
		}
		for _, name := range rc.InterfaceNames() {
			fmt.Printf("%s: %s\n", name, strings.Join(rc.Interfaces[name].Lines, " | "))
		}
	case *configure != "" || *global:
		var contexts []string
		if *configure != "" {
			contexts = strings.Split(*configure, ";")
		}
		check(c.Configure(ctx, contexts, flag.Args()))
		fmt.Println("ok")
	default:
		out, err := c.Exec(ctx, strings.Join(flag.Args(), " "))
		check(err)
		fmt.Println(out)
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
