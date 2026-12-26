package fakeswitch

import (
	"net/netip"
	"sort"
	"strings"
)

// svi6 holds the IPv6 settings of one VLAN interface.
type svi6 struct {
	enabled, noRA bool
	addrs         []netip.Prefix
	linkLocal     string
}

func (s *svi6) lines() []string {
	if s == nil {
		return nil
	}
	var out []string
	if s.enabled {
		out = append(out, "ipv6 enable")
	}
	for _, a := range s.addrs {
		out = append(out, "ipv6 address "+a.String())
	}
	if s.linkLocal != "" {
		out = append(out, "ipv6 address "+s.linkLocal+" link-local")
	}
	if s.noRA {
		out = append(out, "ipv6 nd ra suppress")
	}
	return out
}

// command runs an `ipv6 ...` or `no ipv6 ...` line, as the real switch
// answered it on 2026-12-26. EUI-64 addresses are not imitated.
func (s *svi6) command(f []string) string {
	no := f[0] == "no"
	if no {
		f = f[1:]
	}
	switch line := strings.Join(f, " "); {
	case line == "ipv6 enable":
		if no && len(s.addrs) > 0 {
			return "Failed to disable IPv6 processing because there is an explicit IPv6 address."
		}
		s.enabled = !no
		return ""
	case line == "ipv6 nd ra suppress":
		s.noRA = !no
		return ""
	case len(f) == 4 && f[1] == "address" && f[3] == "link-local":
		s.linkLocal = f[2]
		if no {
			s.linkLocal = ""
		}
		return ""
	case len(f) == 3 && f[1] == "address":
		p, err := netip.ParsePrefix(f[2])
		if err != nil || !p.Addr().Is6() {
			return invalidInput
		}
		for i, a := range s.addrs {
			if no && a == p {
				s.addrs = append(s.addrs[:i], s.addrs[i+1:]...)
				return ""
			}
			if !no && a.Overlaps(p) {
				return "Failed to add IPv6 address. Overlapped with existing address."
			}
		}
		if no {
			return "Failed to delete IPv6 address."
		}
		s.addrs = append(s.addrs, p)
		sort.Slice(s.addrs, func(i, j int) bool { return s.addrs[i].Addr().Less(s.addrs[j].Addr()) })
		return ""
	}
	return invalidInput
}
