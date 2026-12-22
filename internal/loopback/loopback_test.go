package loopback

import "testing"

func TestCheck(t *testing.T) {
	for name, c := range map[string]struct {
		addr string
		ok   bool
	}{
		"loopback":       {"127.0.0.1:20081", true},
		"any_port":       {"127.0.0.1:0", true},
		"all_interfaces": {"0.0.0.0:20081", false},
		"localhost":      {"localhost:20081", false},
		"ipv6":           {"[::1]:20081", false},
		"empty_host":     {":20081", false},
		"remote":         {"192.0.2.1:20081", false},
		"no_port":        {"127.0.0.1", false},
		"named_port":     {"127.0.0.1:http", false},
		"large_port":     {"127.0.0.1:65536", false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Check(c.addr); (err == nil) != c.ok {
				t.Fatalf("Check(%q) = %v", c.addr, err)
			}
		})
	}
}
