package block

import (
	"errors"
	"net/netip"
	"testing"
)

var testProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}

func chain(hops int) Chain {
	c := Chain{TrustedHops: hops, PeerInXFF: true}
	if hops > 0 {
		c.Proxies = testProxies
	}
	return c
}

func TestClient(t *testing.T) {
	noAppend := chain(1)
	noAppend.PeerInXFF = false
	tests := []struct {
		name      string
		chain     Chain
		peer, xff string
		want      string
		drop      Drop
	}{
		{"zero_hops_ignores_xff", chain(0), "198.51.100.7", "203.0.113.9, garbage", "198.51.100.7", ""},
		{"one_hop", chain(1), "10.0.0.1", "198.51.100.7,10.0.0.1", "198.51.100.7", ""},
		{"two_hops", chain(2), "10.0.0.1", "198.51.100.7, 10.0.0.2,\t10.0.0.1", "198.51.100.7", ""},
		{"one_hop_peer_not_in_xff", noAppend, "10.0.0.1", "203.0.113.9, 198.51.100.7", "198.51.100.7", ""},
		{"forged_left_one_hop", chain(1), "10.0.0.1", "203.0.113.9, 198.51.100.7,10.0.0.1", "198.51.100.7", ""},
		{"forged_left_two_hops", chain(2), "10.0.0.1", "203.0.113.9,x:1,, 198.51.100.7,10.0.0.2,10.0.0.1", "198.51.100.7", ""},
		{"private_client_kept", chain(1), "10.0.0.1", "203.0.113.9,10.9.9.9,10.0.0.1", "10.9.9.9", ""},
		{"ipv6", chain(1), "fd00::1", "2001:db8::5,fd00::1", "2001:db8::5", ""},

		{"not_an_ip", chain(1), "10.0.0.1", "unknown,10.0.0.1", "", DropBadAddress},
		{"with_port", chain(1), "10.0.0.1", "203.0.113.9:4000,10.0.0.1", "", DropBadAddress},
		{"brackets", chain(1), "10.0.0.1", "[2001:db8::1],10.0.0.1", "", DropBadAddress},
		{"leading_zero", chain(1), "10.0.0.1", "203.0.113.09,10.0.0.1", "", DropBadAddress},
		{"empty_element", chain(1), "10.0.0.1", "203.0.113.9,,10.0.0.1", "", DropBadAddress},
		{"zone", chain(1), "10.0.0.1", "2001:db8::1%eth0,10.0.0.1", "", DropBadAddress},
		{"bad_peer_zero_hops", chain(0), "198.51.100.7:80", "203.0.113.9", "", DropBadAddress},
		{"bad_peer", chain(1), "", "203.0.113.9,10.0.0.1", "", DropBadAddress},
		{"bad_appended_value", chain(1), "10.0.0.1", "203.0.113.9,x", "", DropBadAddress},

		{"mapped_client", chain(1), "10.0.0.1", "::ffff:203.0.113.9,10.0.0.1", "203.0.113.9", ""},
		{"mapped_proxy", chain(2), "::ffff:10.0.0.1", "203.0.113.9,::ffff:10.0.0.2,10.0.0.1", "203.0.113.9", ""},

		{"short_chain", chain(2), "10.0.0.1", "10.0.0.2,10.0.0.1", "", DropShortChain},
		{"no_xff", chain(1), "10.0.0.1", "", "", DropShortChain},
		{"no_xff_peer_not_appended", noAppend, "10.0.0.1", "", "", DropShortChain},
		{"direct_connection", chain(1), "198.51.100.7", "203.0.113.9,198.51.100.7", "", DropUntrustedProxy},
		{"middle_not_proxy", chain(2), "10.0.0.1", "203.0.113.9,192.0.2.50,10.0.0.1", "", DropUntrustedProxy},
		{"chain_mismatch", chain(1), "10.0.0.1", "203.0.113.9,10.0.0.2", "", DropChainMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var want netip.Addr
			if tt.want != "" {
				want = netip.MustParseAddr(tt.want)
			}
			got, drop := tt.chain.Client(tt.peer, tt.xff)
			if got != want || drop != tt.drop {
				t.Errorf("Client(%q, %q) = %v, %q; want %v, %q", tt.peer, tt.xff, got, drop, want, tt.drop)
			}
		})
	}
}

func TestChainValidate(t *testing.T) {
	proxies := func(s ...string) []netip.Prefix {
		var out []netip.Prefix
		for _, v := range s {
			out = append(out, netip.MustParsePrefix(v))
		}
		return out
	}
	tests := []struct {
		name  string
		chain Chain
		ok    bool
	}{
		{"zero_hops", Chain{}, true},
		{"max_hops", Chain{TrustedHops: MaxTrustedHops, Proxies: proxies("10.0.0.0/8")}, true},
		{"negative", Chain{TrustedHops: -1}, false},
		{"too_many_hops", Chain{TrustedHops: MaxTrustedHops + 1, Proxies: proxies("10.0.0.0/8")}, false},
		{"hops_without_proxies", Chain{TrustedHops: 1}, false},
		{"proxies_without_hops", Chain{Proxies: proxies("10.0.0.0/8")}, false},
		{"wide_proxy", Chain{TrustedHops: 1, Proxies: proxies("10.0.0.0/8", "0.0.0.0/0")}, false},
		{"zero_value_proxy", Chain{TrustedHops: 1, Proxies: []netip.Prefix{{}}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.chain.Validate()
			if (err == nil) != tt.ok || (err != nil && !errors.Is(err, ErrBadChain)) {
				t.Errorf("Validate = %v; want ok=%v", err, tt.ok)
			}
		})
	}
}

func TestParsePrefix(t *testing.T) {
	tests := []struct {
		name, in string
		ok       bool
	}{
		{"v4", "203.0.113.0/24", true},
		{"widest_v4", "10.0.0.0/8", true},
		{"widest_v6", "fc00::/7", true},
		{"too_wide_v4", "10.0.0.0/7", false},
		{"too_wide_v6", "fc00::/6", false},
		{"host_bits", "203.0.113.7/24", false},
		{"mapped", "::ffff:203.0.113.0/120", false},
		{"address_only", "203.0.113.7", false},
		{"zone", "fe80::%eth0/64", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParsePrefix(tt.in)
			var want netip.Prefix
			if tt.ok {
				want = netip.MustParsePrefix(tt.in)
			}
			if got != want || (err == nil) != tt.ok {
				t.Errorf("ParsePrefix(%q) = %v, %v; want ok=%v", tt.in, got, err, tt.ok)
			}
		})
	}
}
