package scenario_test

import (
	"os"
	"strings"
	"testing"

	"github.com/bot-loop/ops-board/local/scenario"
)

func TestLoadRepositoryScenario(t *testing.T) {
	f, err := os.Open("../scenario.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	s, err := scenario.Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if s.Service != "demo-shop" || len(s.Endpoints) != 4 {
		t.Fatalf("service=%q endpoints=%d", s.Service, len(s.Endpoints))
	}
	if c := s.Endpoints[2].Calls; c == nil || c.Count != 6 || c.EachMS != 60 || c.Parallel {
		t.Errorf("calls = %+v", c)
	}
	if c := s.Endpoints[3].Cache; c == nil || c.MissEvery != 4 || c.MissMS != 120 {
		t.Errorf("cache = %+v", c)
	}
}

func TestLoadRejects(t *testing.T) {
	one := func(endpoint string) string { return "service: s\nendpoints:\n  - " + endpoint + "\n" }
	tests := []struct{ name, yaml, want string }{
		{"unknown_field", one(`{method: GET, route: /a, self_mss: 3}`), "self_mss"},
		{"duplicate_endpoint", one(`{method: GET, route: /a}`) + "  - {method: GET, route: /a}\n", "GET /a"},
		{"conflicting_patterns", one(`{method: GET, route: "/a/{id}"}`) + "  - {method: GET, route: \"/a/{name}\"}\n", "/a/{name}"},
		{"duplicate_key", one(`{method: GET, route: /a, route: /b}`), "already defined"},
		{"second_document", one(`{method: GET, route: /a}`) + "---\nservice: t\n", "document"},
		{"empty_file", "", "scenario"},
		{"empty_service", "endpoints:\n  - {method: GET, route: /a}\n", "service"},
		{"no_endpoints", "service: s\n", "endpoints"},
		{"bad_method", one(`{method: get, route: /a}`), "method"},
		{"route_without_slash", one(`{method: GET, route: example.com/a}`), "route"},
		{"bad_pattern", one(`{method: GET, route: "/a/{"}`), "/a/{"},
		{"negative_self_ms", one(`{method: GET, route: /a, self_ms: -1}`), "self_ms"},
		{"large_self_ms", one(`{method: GET, route: /a, self_ms: 60001}`), "self_ms"},
		{"no_peer", one(`{method: GET, route: /a, calls: {name: n, count: 1}}`), "peer"},
		{"zero_count", one(`{method: GET, route: /a, calls: {peer: p, name: n, count: 0}}`), "calls.count"},
		{"large_count", one(`{method: GET, route: /a, calls: {peer: p, name: n, count: 101}}`), "calls.count"},
		{"negative_each_ms", one(`{method: GET, route: /a, calls: {peer: p, name: n, count: 1, each_ms: -1}}`), "each_ms"},
		{"no_key_prefix", one(`{method: GET, route: /a, cache: {miss_every: 1}}`), "key_prefix"},
		{"zero_miss_every", one(`{method: GET, route: /a, cache: {key_prefix: "k:", miss_every: 0}}`), "miss_every"},
		{"negative_hit_ms", one(`{method: GET, route: /a, cache: {key_prefix: "k:", miss_every: 1, hit_ms: -1}}`), "hit_ms"},
		{"large_miss_ms", one(`{method: GET, route: /a, cache: {key_prefix: "k:", miss_every: 1, miss_ms: 60001}}`), "miss_ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := scenario.Load(strings.NewReader(tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, %q를 담은 오류를 기대", err, tt.want)
			}
		})
	}
}

func TestCheckLoopback(t *testing.T) {
	tests := []struct {
		name, addr string
		ok         bool
	}{
		{"loopback", "127.0.0.1:20080", true},
		{"port_zero", "127.0.0.1:0", true},
		{"all_interfaces", "0.0.0.0:20080", false},
		{"localhost", "localhost:20080", false},
		{"ipv6", "[::1]:20080", false},
		{"empty_host", ":20080", false},
		{"remote", "192.0.2.10:20080", false},
		{"no_port", "127.0.0.1", false},
		{"empty_port", "127.0.0.1:", false},
		{"named_port", "127.0.0.1:http", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := scenario.CheckLoopback(tt.addr); (err == nil) != tt.ok {
				t.Fatalf("CheckLoopback(%q) = %v", tt.addr, err)
			}
		})
	}
}
