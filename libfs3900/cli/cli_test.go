package cli_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
	"github.com/0xNF/terraform-provider-fs3900/libfs3900/fakeswitch"
)

func fixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/startup.cfg")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseRealStartupConfig(t *testing.T) {
	rc := cli.ParseRunningConfig(fixture(t))

	if got := len(rc.VLANs); got != 14 {
		t.Errorf("VLAN count = %d, want 14", got)
	}
	if rc.VLANs[1036].Name != "Work" {
		t.Errorf("VLAN 1036 = %+v", rc.VLANs[1036])
	}

	p1 := rc.Interfaces["ethernet 1/1"]
	if p1 == nil || p1.Description == nil || *p1.Description != "firewall mgmt" {
		t.Fatalf("1/1 = %+v", p1)
	}
	// "lldp tlv ..." is printed unindented inside the 1/1 block and must
	// not end it.
	if p1.Mode == nil || *p1.Mode != "access" || p1.AccessVLAN == nil || *p1.AccessVLAN != 100 || !p1.PowerSave {
		t.Errorf("1/1 switchport = %+v", p1)
	}
	if p3 := rc.Interfaces["ethernet 1/3"]; p3.PowerSave {
		t.Error("1/3 has no power-save line")
	}

	p26 := rc.Interfaces["ethernet 1/26"]
	want := []int{100, 900, 1000, 1001, 1002, 1016, 1032, 1033, 1034, 1035, 1036, 1048, 1255}
	if !reflect.DeepEqual(p26.TrunkAllowedVLANs, want) {
		t.Errorf("1/26 trunk = %v", p26.TrunkAllowedVLANs)
	}
	if !p26.NoNegotiation || p26.MTU == nil || *p26.MTU != 9014 || *p26.Mode != "trunk" {
		t.Errorf("1/26 = %+v", p26)
	}

	if _, ok := rc.Interfaces["vlan 100"]; !ok {
		t.Error("interface vlan 100 missing")
	}
	if got := rc.VLANUsers(900); !reflect.DeepEqual(got, []string{"ethernet 1/25", "ethernet 1/26", "ethernet 1/28"}) {
		t.Errorf("users of VLAN 900 = %v", got)
	}
	if got := rc.VLANUsers(100); len(got) != 14 || got[len(got)-1] != "vlan 100" { // 12 access ports, 1/26, and the L3 interface
		t.Errorf("users of VLAN 100 = %v", got)
	}
	if got := rc.VLANUsers(1255); len(got) != 2 {
		t.Errorf("users of VLAN 1255 = %v", got)
	}
	if got := len(rc.Interfaces); got != 30 { // 28 ports + vlan 1 + vlan 100
		t.Errorf("interface count = %d, want 30: %v", got, rc.InterfaceNames())
	}
}

// running_live.cfg is `show running-config` as the real switch (firmware
// 1.7.7) prints it, minus credentials. It differs from the saved startup file:
// upper-case indented VLAN lines, unnamed VLANs as a range, native VLAN.
func TestParseLiveRunningConfig(t *testing.T) {
	b, err := os.ReadFile("testdata/running_live.cfg")
	if err != nil {
		t.Fatal(err)
	}
	rc := cli.ParseRunningConfig(string(b))
	if got := len(rc.VLANs); got != 27 {
		t.Errorf("VLAN count = %d, want 27: %v", got, rc.VLANIDs())
	}
	if rc.VLANs[100].Name != "Mgt" {
		t.Errorf("VLAN 100 = %+v", rc.VLANs[100])
	}
	for id := 1036; id <= 1047; id++ {
		if v, ok := rc.VLANs[id]; !ok || v.Name != "" {
			t.Errorf("VLAN %d from the unnamed range: %+v, present=%v", id, v, ok)
		}
	}
	// Generic sections, used by fs3900_config_lines.
	global := strings.Join(rc.LinesIn(""), "\n")
	for _, want := range []string{"ntp server pool.ntp.org", "jumbo frame", "ip route 0.0.0.0 0.0.0.0 203.0.113.1", "ip ssh server enable", "no service telnet enable"} {
		if !strings.Contains(global, want) {
			t.Errorf("global lines lack %q", want)
		}
	}
	if strings.Contains(global, "switchport") || strings.Contains(global, "interface ") {
		t.Error("block content leaked into the global lines")
	}
	if got := rc.LinesIn("interface vlan 100"); !reflect.DeepEqual(got, []string{"ip address 203.0.113.4 255.255.255.0"}) {
		t.Errorf("interface vlan 100 = %q", got)
	}
	if got := rc.LinesIn("interface ethernet 1/27"); len(got) != 8 || got[0] != "capabilities 100full" {
		t.Errorf("ethernet 1/27 = %q", got)
	}
	if got := rc.LinesIn("line vty"); len(got) != 0 {
		t.Errorf("line vty = %q", got)
	}

	p23 := rc.Interfaces["ethernet 1/23"]
	if p23.NativeVLAN == nil || *p23.NativeVLAN != 100 {
		t.Errorf("1/23 native VLAN = %v", p23.NativeVLAN)
	}
	if !reflect.DeepEqual(p23.TrunkAllowedVLANs, []int{1, 1016, 1032, 1033, 1048}) {
		t.Errorf("1/23 trunk = %v", p23.TrunkAllowedVLANs)
	}
	if got := len(rc.Interfaces); got != 30 {
		t.Errorf("interface count = %d, want 30", got)
	}
}

// The switch wraps at 80 columns unless told otherwise; a wrapped trunk list
// must not be read as a shorter one.
func TestLongLinesSurviveWrapping(t *testing.T) {
	_, c := start(t, nil)
	ctx := context.Background()
	if err := c.Configure(ctx, []string{"vlan database"}, []string{"vlan 2001-2060"}); err != nil {
		t.Fatal(err)
	}
	var odd []int
	for id := 2001; id <= 2060; id += 2 {
		odd = append(odd, id)
	}
	list := cli.FormatVLANList(odd) // 30 ids, no ranges: well over 80 columns
	if err := c.Configure(ctx, []string{"interface ethernet 1/7"},
		[]string{"switchport mode trunk", "switchport trunk allowed vlan add " + list}); err != nil {
		t.Fatal(err)
	}
	rc, err := c.RunningConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := rc.Interfaces["ethernet 1/7"].TrunkAllowedVLANs; !reflect.DeepEqual(got, odd) {
		t.Errorf("trunk = %v", got)
	}
}

func TestVLANList(t *testing.T) {
	ids, err := cli.ParseVLANList("900,1000-1002,1016")
	if err != nil || !reflect.DeepEqual(ids, []int{900, 1000, 1001, 1002, 1016}) {
		t.Fatalf("got %v, %v", ids, err)
	}
	if s := cli.FormatVLANList([]int{1016, 1002, 900, 1000, 1001, 1001}); s != "900,1000-1002,1016" {
		t.Errorf("format = %q", s)
	}
	for _, bad := range []string{"a", "5-3", "0", "4095", "1-"} {
		if _, err := cli.ParseVLANList(bad); err == nil {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func start(t *testing.T, tweak func(*fakeswitch.Switch)) (*fakeswitch.Switch, *cli.Client) {
	t.Helper()
	sw := fakeswitch.New()
	sw.LoadConfig(fixture(t))
	if tweak != nil {
		tweak(sw)
	}
	if err := sw.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sw.Close)
	host, port := sw.Addr()
	c := cli.New(cli.Config{
		Host: host, Port: port, Username: sw.Username, Password: sw.Password,
		HostKey: sw.HostKey(), Timeout: 5 * time.Second, Logf: t.Logf,
	})
	t.Cleanup(c.Close)
	return sw, c
}

func TestFakeRoundTripsRealConfig(t *testing.T) {
	_, c := start(t, nil)
	rc, err := c.RunningConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := cli.ParseRunningConfig(fixture(t))
	if !reflect.DeepEqual(rc.VLANs, want.VLANs) {
		t.Errorf("VLANs differ: %v", rc.VLANs)
	}
	for _, name := range []string{"ethernet 1/1", "ethernet 1/23", "ethernet 1/26", "ethernet 1/28"} {
		g, w := *rc.Interfaces[name], *want.Interfaces[name]
		g.Lines, w.Lines = nil, nil
		if !reflect.DeepEqual(g, w) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, g, w)
		}
	}
}

func TestPagerFallback(t *testing.T) {
	_, c := start(t, func(sw *fakeswitch.Switch) {
		sw.PageLines = 20
		sw.NoTerminalLength = true
		sw.NoTerminalWidth = true
	})
	rc, err := c.RunningConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(rc.Raw), "more") {
		t.Error("pager text leaked into the output")
	}
	// 1/26's trunk line is 86 columns, so it arrives wrapped and must be rejoined.
	if n := len(rc.Interfaces["ethernet 1/26"].TrunkAllowedVLANs); n != 13 {
		t.Errorf("1/26 trunk has %d VLANs, want 13 (line wrap not undone)", n)
	}
	if len(rc.Interfaces) != 30 || len(rc.VLANs) != 14 { // 28 ports, `interface vlan 1` and `interface vlan 100`
		t.Errorf("got %d interfaces, %d vlans", len(rc.Interfaces), len(rc.VLANs))
	}
}

func TestConfigureAndErrors(t *testing.T) {
	sw, c := start(t, nil)
	ctx := context.Background()

	if err := c.Configure(ctx, []string{"vlan database"}, []string{"vlan 2000 name Scratch"}); err != nil {
		t.Fatal(err)
	}
	rc, err := c.RunningConfig(ctx)
	if err != nil || rc.VLANs[2000].Name != "Scratch" {
		t.Fatalf("vlan 2000 = %+v, %v", rc.VLANs[2000], err)
	}

	// A rejected command stops the batch and is reported with its output.
	err = c.Configure(ctx, []string{"interface ethernet 1/5"},
		[]string{"description one", "switchport mtu 99999", "description two"})
	var ce *cli.CommandError
	if !errors.As(err, &ce) || ce.Command != "switchport mtu 99999" {
		t.Fatalf("err = %v", err)
	}
	rc, _ = c.RunningConfig(ctx)
	if d := rc.Interfaces["ethernet 1/5"].Description; d == nil || *d != "one" {
		t.Errorf("description = %v, want the batch to stop after the first command", d)
	}

	// The session must be back in exec mode and usable.
	out, err := c.Exec(ctx, "show version")
	if err != nil || !strings.Contains(out, "Operation Code Version") {
		t.Fatalf("show version after error: %q, %v", out, err)
	}
	h := sw.History()
	if h[len(h)-3] != "end" {
		t.Errorf("expected `end` after the failed batch, history tail: %v", h[len(h)-3:])
	}
}

func TestSaveConfig(t *testing.T) {
	sw, c := start(t, nil)
	// With no name given, the file `dir` marks Active is written.
	if err := c.SaveConfig(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if sw.Saves() != 1 || sw.SavedTo() != "fs_s3900_startup1.cfg" {
		t.Errorf("saves = %d to %q", sw.Saves(), sw.SavedTo())
	}
	if _, err := c.Exec(context.Background(), "show version"); err != nil {
		t.Fatal(err)
	}
}

func TestWrongHostKeyRefused(t *testing.T) {
	sw, _ := start(t, nil)
	other := fakeswitch.New()
	if err := other.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	host, port := sw.Addr()
	c := cli.New(cli.Config{Host: host, Port: port, Username: sw.Username, Password: sw.Password,
		HostKey: other.HostKey(), Timeout: 3 * time.Second})
	if _, err := c.Exec(context.Background(), "show version"); err == nil {
		t.Fatal("connected despite host key mismatch")
	}
}

func TestKnownHostsSelectsAlgorithm(t *testing.T) {
	sw, _ := start(t, nil)
	host, port := sw.Addr()
	kh := t.TempDir() + "/known_hosts"
	line := "[" + host + "]:" + strconv.Itoa(port) + " " + sw.HostKey() + "\n"
	if err := os.WriteFile(kh, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	c := cli.New(cli.Config{Host: host, Port: port, Username: sw.Username, Password: sw.Password,
		KnownHostsFile: kh, Timeout: 3 * time.Second})
	defer c.Close()
	if _, err := c.Exec(context.Background(), "show version"); err != nil {
		t.Fatal(err)
	}

	empty := t.TempDir() + "/known_hosts"
	_ = os.WriteFile(empty, nil, 0o600)
	c2 := cli.New(cli.Config{Host: host, Port: port, Username: sw.Username, Password: sw.Password,
		KnownHostsFile: empty, Timeout: 3 * time.Second})
	if _, err := c2.Exec(context.Background(), "show version"); err == nil || !strings.Contains(err.Error(), "no host key") {
		t.Fatalf("unknown host: err = %v", err)
	}
}

// `hostname` changes the prompt in the middle of a config batch; the session
// has to follow it, and keep working afterwards.
func TestHostnameChangesPrompt(t *testing.T) {
	_, c := start(t, nil)
	ctx := context.Background()
	if err := c.Configure(ctx, nil, []string{"hostname lab", "ntp client"}); err != nil {
		t.Fatal(err)
	}
	rc, err := c.RunningConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rc.LinesIn(""), "hostname lab") || !slices.Contains(rc.LinesIn(""), "ntp client") {
		t.Fatalf("global lines: %q", rc.LinesIn(""))
	}
	if err := c.Configure(ctx, nil, []string{"no hostname"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "show running-config"); err != nil {
		t.Fatal(err)
	}
}

// A rate limit that is off still prints its remembered rate; the default
// rate prints without a number.
func TestRateLimitForms(t *testing.T) {
	rc := cli.ParseRunningConfig(strings.Join([]string{
		"interface ethernet 1/1",
		" rate-limit input 64000",
		" no rate-limit input",
		" rate-limit output",
		" no snmp-server enable port-traps link-up-down",
		" storm-control broadcast packet-rate 500",
		"!",
		"interface ethernet 1/2",
		" rate-limit input 128000",
		"!",
	}, "\n"))
	p1, p2 := rc.Interfaces["ethernet 1/1"], rc.Interfaces["ethernet 1/2"]
	if p1 == nil || p2 == nil {
		t.Fatalf("interfaces: %v", rc.InterfaceNames())
	}
	if p1.RateLimitInput != 0 || p1.RateLimitOutput != cli.DefaultRateLimit || !p1.NoLinkTraps || p1.StormControl["broadcast"] != 500 {
		t.Errorf("1/1 = %+v", p1)
	}
	if p2.RateLimitInput != 128000 || p2.RateLimitOutput != 0 || p2.NoLinkTraps {
		t.Errorf("1/2 = %+v", p2)
	}
}

// The switch prints most MLD snooping lines indented although they are
// global; they must stay global lines and not become a block.
func TestIndentedMLDLinesAreGlobal(t *testing.T) {
	rc := cli.ParseRunningConfig("!\nvoice vlan 2000\n!\n ipv6 mld snooping\n ipv6 mld snooping querier\nipv6 mld snooping vlan 2000 mrouter interface ethernet 1/9\n ipv6 mld snooping vlan 2000 static-group ff05::1:3 interface ethernet 1/9\nipv6 mld snooping vlan 2000 fast-leave\n!\nIP access-list tofu\n permit any\n!\n")
	want := []string{"voice vlan 2000", "ipv6 mld snooping", "ipv6 mld snooping querier",
		"ipv6 mld snooping vlan 2000 mrouter interface ethernet 1/9",
		"ipv6 mld snooping vlan 2000 static-group ff05::1:3 interface ethernet 1/9",
		"ipv6 mld snooping vlan 2000 fast-leave", "IP access-list tofu"}
	if got := rc.LinesIn(""); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("global lines:\n got %q\nwant %q", got, want)
	}
	if got := rc.LinesIn("IP access-list tofu"); len(got) != 1 || got[0] != "permit any" {
		t.Errorf("access list block: %q", got)
	}
}
