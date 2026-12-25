package cli_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
	"github.com/0xNF/terraform-provider-fs3900/libfs3900/fakeswitch"
)

func rsaKey(t *testing.T) (pemBytes []byte, pub ssh.PublicKey) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if pub, err = ssh.NewPublicKey(&k.PublicKey); err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}), pub
}

func TestLoginKeys(t *testing.T) {
	_, pub := rsaKey(t)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	// One account per position a line break can have, so that it falls on
	// every character once, the spaces in the comment included.
	want, listed := map[string]string{}, map[string]string{}
	for n := 0; n < 78; n++ {
		user := fmt.Sprintf("user%d", n)
		want[user] = "a b " + strings.Repeat("c", n) + " me@example.org"
		listed[user] = line + " " + want[user]
	}
	_, c := start(t, func(sw *fakeswitch.Switch) { sw.LoginKeys = listed })
	keys, err := c.LoginKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != len(want) {
		t.Fatalf("got %d keys, want %d", len(keys), len(want))
	}
	for _, k := range keys {
		if k.PublicKey != line || k.Fingerprint != ssh.FingerprintSHA256(pub) || k.Comment != want[k.Username] || k.Type != "ssh-rsa" {
			t.Errorf("%+v", k)
		}
	}
}

func TestLoginWithKey(t *testing.T) {
	pemBytes, pub := rsaKey(t)
	sw := fakeswitch.New()
	sw.LoginKeys = map[string]string{"admin": string(ssh.MarshalAuthorizedKey(pub))}
	if err := sw.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer sw.Close()
	host, port := sw.Addr()
	c := cli.New(cli.Config{Host: host, Port: port, Username: "admin", PrivateKeyPEM: pemBytes, HostKey: sw.HostKey(), Timeout: 5 * time.Second})
	defer c.Close()
	if _, err := c.RunningConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestLoginKeysNone(t *testing.T) {
	_, c := start(t, nil)
	if keys, err := c.LoginKeys(context.Background()); err != nil || len(keys) != 0 {
		t.Errorf("keys = %v, err = %v", keys, err)
	}
}

func TestTruncatedLoginKeyIsAnError(t *testing.T) {
	_, pub := rsaKey(t)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	if keys, err := cli.ParseLoginKeys("admin:\n" + line[:len(line)-20] + "\n"); err == nil {
		t.Errorf("no error, keys = %v", keys)
	}
}

func TestSecretsAreRedacted(t *testing.T) {
	var log strings.Builder
	sw := fakeswitch.New()
	if err := sw.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer sw.Close()
	host, port := sw.Addr()
	c := cli.New(cli.Config{Host: host, Port: port, Username: "admin", Password: "fake", HostKey: sw.HostKey(),
		Timeout: 5 * time.Second, Logf: func(f string, a ...any) { fmt.Fprintf(&log, f+"\n", a...) }})
	defer c.Close()
	cmds := []string{
		"snmp-server community S3CRET ro",
		"no snmp-server community S3CRET",
		"no snmp-server community S3CRET", // refused
		"snmp-server community S3CRET ro bogus arguments",
		"snmp-server trap target-address 192.0.2.1 S3CRET version 2c",
		"snmp-server usm-user u g v3 auth sha S3CRET99 priv aes128 S3CRET99",
		"snmp-server usm-user u g v3 auth sha S3CRET", // too short
		"username x password 7 S3CRET",
	}
	failed := 0
	for _, cmd := range cmds {
		if err := c.Configure(context.Background(), nil, []string{cmd}); err != nil {
			failed++
			if strings.Contains(err.Error(), "S3CRET") {
				t.Errorf("error shows the secret: %v", err)
			}
		}
	}
	if failed < 2 {
		t.Errorf("only %d commands failed", failed)
	}
	if strings.Contains(log.String(), "S3CRET") || !strings.Contains(log.String(), "snmp-server community <redacted> ro") {
		t.Errorf("log:\n%s", log.String())
	}
}

func TestRefusedLoginNamesTheKey(t *testing.T) {
	pemBytes, pub := rsaKey(t)
	sw := fakeswitch.New()
	if err := sw.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer sw.Close()
	host, port := sw.Addr()
	c := cli.New(cli.Config{Host: host, Port: port, Username: "ops", Password: "wr0ng", PrivateKeyPEM: pemBytes,
		HostKey: sw.HostKey(), Timeout: 5 * time.Second})
	defer c.Close()
	_, err := c.RunningConfig(context.Background())
	if err == nil {
		t.Fatal("login succeeded")
	}
	for _, want := range []string{`"ops"`, ssh.FingerprintSHA256(pub), "the password"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "wr0ng") {
		t.Errorf("error shows the password: %v", err)
	}
}
