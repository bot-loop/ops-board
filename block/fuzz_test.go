package block

import (
	"strings"
	"testing"
)

func FuzzParseLine(f *testing.F) {
	f.Add([]byte(logLine("/login?a=1")))
	f.Add([]byte(logLine("/%6c%2f..%2f")))
	f.Add([]byte(logLine("/" + strings.Repeat("a", MaxPathBytes))))
	f.Add([]byte(`{"time":"2026-12-28T00:55:01Z","peer":null,"xff":"\u0080\u00ff","path":null,"status":0}`))
	f.Add([]byte(`{"time":"2026-12-28T00:55:01Z","status":600}`))
	f.Add([]byte(`null`))
	f.Add([]byte{0xff, '{'})
	f.Fuzz(func(t *testing.T, data []byte) {
		l, drop := ParseLine(data)
		if drop != "" {
			return
		}
		if l.Status != 0 && (l.Status < 100 || l.Status > 599) {
			t.Errorf("status = %d", l.Status)
		}
		if l.Path != "" && (!strings.HasPrefix(l.Path, "/") || len(l.Path) > MaxPathBytes) {
			t.Errorf("path = %q (%d바이트)", l.Path, len(l.Path))
		}
	})
}

func FuzzClientIgnoresPrefix(f *testing.F) {
	f.Add("203.0.113.9", "10.0.0.1", "198.51.100.7,10.0.0.1")
	f.Add("203.0.113.9, unknown,,[::1]:80", "::ffff:203.0.113.9", "::ffff:198.51.100.7,10.0.0.1")
	f.Add("", "fe80::1%eth0", "2001:db8::1%eth0,fd00::1")
	f.Add(",", "fd00::1", "2001:db8::5,fd00::1")
	proper := map[int]string{1: "198.51.100.7,10.0.0.1", 2: "198.51.100.7, 10.0.0.2,10.0.0.1"}
	f.Fuzz(func(t *testing.T, prefix, peer, xff string) {
		for hops, value := range proper {
			want, wantDrop := chain(hops).Client("10.0.0.1", value)
			got, drop := chain(hops).Client("10.0.0.1", prefix+","+value)
			if got != want || drop != wantDrop || drop != "" {
				t.Errorf("hops %d: 앞에 %q를 붙이면 %v, %q; 원래 %v, %q", hops, prefix, got, drop, want, wantDrop)
			}
		}
		got, drop := chain(0).Client(peer, xff)
		if without, withoutDrop := chain(0).Client(peer, ""); got != without || drop != withoutDrop {
			t.Errorf("hops 0: XFF %q에 따라 결과가 다름", xff)
		}
		for hops := range 3 {
			a, drop := chain(hops).Client(peer, xff)
			if drop == "" && (!a.IsValid() || a.Zone() != "" || a.Is4In6()) {
				t.Errorf("hops %d: Client(%q, %q) = %v", hops, peer, xff, a)
			}
		}
	})
}
