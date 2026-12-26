package provider

import (
	"reflect"
	"testing"
)

func TestIPv6Commands(t *testing.T) {
	const a, b = "2001:db8:0:ff::4/76", "2001:db8:0:ff::5/76"
	for name, c := range map[string]struct {
		cur, want IPv6Settings
		cmds      []string
	}{
		"other spelling":     {IPv6Settings{Addresses: []string{a}}, IPv6Settings{Addresses: []string{"2001:DB8:0:00FF:0::4/76"}}, nil},
		"remove before add":  {IPv6Settings{Addresses: []string{a}}, IPv6Settings{Addresses: []string{b}}, []string{"no ipv6 address " + a, "ipv6 address " + b}},
		"suppress RA first":  {IPv6Settings{}, IPv6Settings{Enabled: true, SuppressRA: true, Addresses: []string{a}}, []string{"ipv6 nd ra suppress", "ipv6 enable", "ipv6 address " + a}},
		"disable last":       {IPv6Settings{Enabled: true, Addresses: []string{a}}, IPv6Settings{}, []string{"no ipv6 address " + a, "no ipv6 enable"}},
		"by hand link-local": {IPv6Settings{Addresses: []string{a, "fe80::1 link-local"}}, IPv6Settings{Addresses: []string{a}}, []string{"no ipv6 address fe80::1 link-local"}},
		"prefix length":      {IPv6Settings{Addresses: []string{a}}, IPv6Settings{Addresses: []string{"2001:db8:0:ff::4/64"}}, []string{"no ipv6 address " + a, "ipv6 address 2001:db8:0:ff::4/64"}},
	} {
		if got, _ := ipv6Commands(c.cur, c.want); !reflect.DeepEqual(got, c.cmds) {
			t.Errorf("%s: %q, want %q", name, got, c.cmds)
		}
	}
}

func TestCarriesPeer(t *testing.T) {
	for name, c := range map[string]struct {
		peer     string
		removed  []string
		turnsOff bool
		want     bool
	}{
		"IPv4 session":           {"192.0.2.1", []string{"2001:db8::4/64"}, true, false},
		"that address":           {"2001:db8::4", []string{"2001:db8::4/64"}, false, true},
		"another address":        {"2001:db8::4", []string{"2001:db8:1::4/64"}, false, false},
		"EUI-64 in the prefix":   {"2001:db8::1:2:3:4", []string{"2001:db8::/64 eui-64"}, false, true},
		"link-local, IPv6 off":   {"fe80::1%eth0", nil, true, true},
		"link-local, IPv6 on":    {"fe80::1%eth0", []string{"2001:db8::4/64"}, false, false},
		"link-local set by hand": {"fe80::1%eth0", []string{"fe80::1 link-local"}, false, true},
	} {
		if got := carriesPeer(c.peer, c.removed, c.turnsOff); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestCheckIPv6Addresses(t *testing.T) {
	for _, ok := range [][]string{nil, {"2001:DB8:0:00ff::4/76", "2001:db8:1::4/64"}, {"2001:db8::1/128"}} {
		if msg := checkIPv6Addresses(ok); msg != "" {
			t.Errorf("%q: %s", ok, msg)
		}
	}
	for _, bad := range [][]string{{"2001:db8::4"}, {"192.0.2.1/24"}, {"::ffff:192.0.2.1/128"}, {"fe80::1/64"}, {"ff02::1/64"}, {"::1/128"},
		{"2001:db8::4/76", "2001:db8::5/76"}, {"2001:db8::4/64", "2001:DB8::4/64"}} {
		if checkIPv6Addresses(bad) == "" {
			t.Errorf("%q accepted", bad)
		}
	}
}
