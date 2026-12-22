package block

import (
	"errors"
	"net/netip"
	"testing"
)

func TestCheckTarget(t *testing.T) {
	for name, c := range map[string]struct {
		prefix string
		ok     bool
	}{
		"v4_host":       {"203.0.113.7/32", true},
		"v4_24":         {"203.0.113.0/24", true},
		"v6_64":         {"2001:db8::/64", true},
		"v6_48":         {"2001:db8::/48", true},
		"v4_23":         {"203.0.112.0/23", false},
		"v6_47":         {"2001:db8::/47", false},
		"host_bits":     {"203.0.113.7/24", false},
		"private":       {"192.168.1.1/32", false},
		"private_10":    {"10.1.2.0/24", false},
		"cgnat":         {"100.64.0.1/32", false},
		"loopback":      {"127.0.0.1/32", false},
		"loopback_v6":   {"::1/128", false},
		"link_local":    {"169.254.1.1/32", false},
		"link_local_v6": {"fe80::/64", false},
		"multicast":     {"224.0.0.1/32", false},
		"mapped":        {"::ffff:203.0.113.7/128", false},
		"nat64":         {"64:ff9b::/64", false},
		"6to4":          {"2002:cb00:7107::/48", false},
		"teredo":        {"2001:0:1::/64", false},
		"unique_local":  {"fd00::/64", false},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckTarget(netip.MustParsePrefix(c.prefix))
			if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrBadTarget)) {
				t.Errorf("%v", err)
			}
		})
	}
	if err := CheckTarget(netip.Prefix{}); !errors.Is(err, ErrBadTarget) {
		t.Errorf("zero: %v", err)
	}
}

// 표의 줄마다 하나씩 거부한다.
func TestCheckTargetProtectedTable(t *testing.T) {
	for _, p := range protected {
		bits := max(p.Bits(), MinBitsV6)
		if p.Addr().Is4() {
			bits = max(p.Bits(), MinBitsV4)
		}
		inside := netip.PrefixFrom(p.Addr(), bits).Masked()
		if err := CheckTarget(inside); !errors.Is(err, ErrBadTarget) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if len(protected) != 25 {
		t.Errorf("보호 대역 %d개", len(protected))
	}
}

func TestOverlaps(t *testing.T) {
	list := []netip.Prefix{netip.MustParsePrefix("2001:db8::1/128")}
	if !Overlaps(list, netip.MustParsePrefix("2001:db8::/64")) || Overlaps(list, netip.MustParsePrefix("2001:db8:1::/64")) || Overlaps(nil, list[0]) {
		t.Error("겹침 판정")
	}
}
