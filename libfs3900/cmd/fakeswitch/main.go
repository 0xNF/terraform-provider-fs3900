// Command fakeswitch runs the simulated FS S3900 CLI as a standalone SSH
// server, for trying the provider with tofu without touching real hardware.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/fakeswitch"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:2222", "address to listen on")
	config := flag.String("config", "", "saved switch config to start from (e.g. startup1.cfg)")
	password := flag.String("password", "fake", "password for user admin")
	pager := flag.Int("pager", 0, "page output every N lines until `terminal length 0`")
	loginKey := flag.String("login-key", "", "authorized_keys line that 'show public-key user' lists for user admin")
	flag.Parse()

	sw := fakeswitch.New()
	sw.Password = *password
	sw.PageLines = *pager
	if *loginKey != "" {
		sw.LoginKeys = map[string]string{"admin": *loginKey}
	}
	if *config != "" {
		text, err := os.ReadFile(*config)
		if err != nil {
			log.Fatal(err)
		}
		sw.LoadConfig(string(text))
	}
	if err := sw.Start(*listen); err != nil {
		log.Fatal(err)
	}
	host, port := sw.Addr()
	fmt.Printf("fake switch on %s:%d, user admin\nexport FS3900_HOST=%s FS3900_PORT=%d FS3900_USERNAME=admin FS3900_PASSWORD=%s\nexport FS3900_HOST_KEY='%s'\n",
		host, port, host, port, *password, sw.HostKey())

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	<-stop
	fmt.Println("\nfinal running-config:\n" + sw.RunningConfig())
}
