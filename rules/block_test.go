package rules

import (
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/block"
)

func blockRuleText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("block.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func loadedBlock(t *testing.T, edits ...string) Block {
	t.Helper()
	b, err := LoadBlock(strings.NewReader(edit(t, blockRuleText(t), edits...)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// edit은 old, new 짝을 차례로 바꾼다. old가 없으면 시험이 아무것도 보지 않으므로 실패한다.
func edit(t *testing.T, s string, pairs ...string) string {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("없는 문자열: %q", pairs[i])
		}
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
}

func TestLoadBlock(t *testing.T) {
	b := loadedBlock(t)
	if b.ID != "block-abuse" || len(b.Version) != 16 || b.Severity != "ticket" || b.Window != 5*time.Minute ||
		b.Grace != 30*time.Second || b.Chain.TrustedHops != 0 || !b.Chain.PeerInXFF || b.IPv4Prefix != 32 ||
		b.IPv6Prefix != 64 || b.MaxClients != 200000 || len(b.Checks) != 3 || b.Checks[1].MinErrorRatio != 0.9 ||
		b.MaxTargets != 20 || len(b.NeverBlock) != 1 || b.Gateway != "local-envoy" || b.TTL != time.Hour ||
		b.Cooldown != 2*time.Hour || b.MaxPerDay != 20 {
		t.Errorf("%+v", b)
	}
	b = loadedBlock(t, "trusted_hops: 0", "trusted_hops: 1", "trusted_proxies: []", "trusted_proxies: [10.0.0.0/8]")
	if b.Chain.TrustedHops != 1 || len(b.Chain.Proxies) != 1 {
		t.Errorf("%+v", b.Chain)
	}
}

func TestLoadBlockRejects(t *testing.T) {
	for name, pairs := range map[string][]string{
		"schema":                {"block_rule.v1", "block_rule.v2"},
		"unknown_field":         {"max_targets: 20", "max_targets: 20\nextra: 1"},
		"id":                    {"id: block-abuse", "id: B"},
		"severity":              {"severity: ticket", "severity: info"},
		"window_long":           {"window: 5m", "window: 16m"},
		"window_seconds":        {"window: 5m", "window: 90s"},
		"grace":                 {"grace: 30s", "grace: 6m"},
		"negative_grace":        {"grace: 30s", "grace: -1s"},
		"no_trusted_hops":       {"  trusted_hops: 0", "  # 0"},
		"no_peer_in_xff":        {"  peer_in_xff: true\n", ""},
		"hops_without_proxies":  {"trusted_hops: 0", "trusted_hops: 1"},
		"null_proxy_item":       {"trusted_hops: 0", "trusted_hops: 1", "trusted_proxies: []", "trusted_proxies: [10.0.0.0/8, null]"},
		"ipv4_prefix_23":        {"ipv4_prefix: 32", "ipv4_prefix: 23"},
		"ipv4_prefix_33":        {"ipv4_prefix: 32", "ipv4_prefix: 33"},
		"ipv6_prefix_47":        {"ipv6_prefix: 64", "ipv6_prefix: 47"},
		"ipv6_prefix_65":        {"ipv6_prefix: 64", "ipv6_prefix: 65"},
		"max_clients":           {"max_clients: 200000", "max_clients: 999"},
		"check_id_duplicate":    {"id: total-rate", "id: login-rate"},
		"check_path_relative":   {"path: /login", "path: login"},
		"check_path_unclean":    {"path: /login", "path: /login/"},
		"check_min_requests":    {"min_requests: 100", "min_requests: 9"},
		"check_ratio_zero":      {"min_error_ratio: 0.9", "min_error_ratio: 0"},
		"check_ratio_over":      {"min_error_ratio: 0.9", "min_error_ratio: 1.1"},
		"check_ratio_nan":       {"min_error_ratio: 0.9", "min_error_ratio: .nan"},
		"max_targets":           {"max_targets: 20", "max_targets: 101"},
		"empty_never_block":     {"  - 192.0.2.0/24\n", "", "never_block:", "never_block: []"},
		"null_never_block_item": {"  - 192.0.2.0/24\n", "  - 192.0.2.0/24\n  - null\n"},
		"bad_never_block":       {"192.0.2.0/24", "192.0.2.1/24"},
		"gateway":               {"gateway: local-envoy", "gateway: Local"},
		"no_ttl":                {"  ttl: 1h\n", ""},
		"ttl_short":             {"ttl: 1h", "ttl: 4m"},
		"ttl_over_one_day":      {"ttl: 1h", "ttl: 25h", "cooldown: 2h", "cooldown: 48h"},
		"ttl_fraction":          {"ttl: 1h", "ttl: 1h0.5s"},
		"short_cooldown":        {"cooldown: 2h", "cooldown: 89m"},
		"long_cooldown":         {"cooldown: 2h", "cooldown: 169h"},
		"max_per_day":           {"max_per_day: 20", "max_per_day: 51"},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := LoadBlock(strings.NewReader(edit(t, blockRuleText(t), pairs...)))
			if !errors.Is(err, ErrBadRule) {
				t.Errorf("%+v %v", b, err)
			}
		})
	}
	var checks strings.Builder
	checks.WriteString("checks:\n")
	for _, c := range "abcdefgh" {
		checks.WriteString("  - {id: extra-" + string(c) + ", path: /, min_requests: 10}\n")
	}
	if _, err := LoadBlock(strings.NewReader(edit(t, blockRuleText(t), "checks:\n", checks.String()))); !errors.Is(err, ErrBadRule) {
		t.Errorf("checks 11개: %v", err)
	}
}

func TestBlockRange(t *testing.T) {
	b := loadedBlock(t)
	for now, want := range map[string]string{
		"2026-12-28T01:00:30Z":      "2026-12-28T01:00:00Z",
		"2026-12-28T01:00:29Z":      "2026-12-28T00:59:00Z",
		"2026-12-28T10:01:45+09:00": "2026-12-28T01:01:00Z",
	} {
		at, err := time.Parse(time.RFC3339, now)
		if err != nil {
			t.Fatal(err)
		}
		from, to := b.Range(at)
		if to.Format(time.RFC3339) != want || to.Sub(from) != 5*time.Minute || from.Location() != time.UTC {
			t.Errorf("%s: %s %s", now, from, to)
		}
	}
}

// client는 login, error-ratio, total-rate 순서의 수를 가진 대역이다.
func client(prefix string, counts ...block.Count) block.Client {
	return block.Client{Prefix: netip.MustParsePrefix(prefix), Counts: counts}
}

func TestJudgeBlock(t *testing.T) {
	login := func(n int64) []block.Count { return []block.Count{{Requests: n}, {Requests: n}, {Requests: n}} }
	ratio := func(n, errs int64) []block.Count {
		return []block.Count{{}, {Requests: n, Errors: errs}, {Requests: n, Errors: errs}}
	}
	for name, c := range map[string]struct {
		prefix         string
		counts         []block.Count
		check, exclude string // check가 비면 대상 아님
	}{
		"at_min_requests":            {"203.0.113.1/32", login(100), "login-rate", ""},
		"below_min_requests":         {"203.0.113.1/32", login(99), "", ""},
		"at_error_ratio":             {"203.0.113.1/32", ratio(300, 270), "error-ratio", ""},
		"below_error_ratio":          {"203.0.113.1/32", ratio(300, 269), "", ""},
		"ratio_below_min_requests":   {"203.0.113.1/32", ratio(299, 299), "", ""},
		"total":                      {"203.0.113.1/32", ratio(3000, 0), "total-rate", ""},
		"first_check_wins":           {"203.0.113.1/32", []block.Count{{Requests: 100}, {Requests: 400, Errors: 400}, {Requests: 4000}}, "login-rate", ""},
		"never_block":                {"192.0.2.10/32", login(100), "login-rate", ExcludeNeverBlock},
		"never_block_inside_v6_64":   {"2001:db8:0:9::/64", login(100), "login-rate", ExcludeNeverBlock},
		"trusted_proxy":              {"203.0.113.250/32", login(100), "login-rate", ExcludeTrustedProxy},
		"protected":                  {"10.0.0.5/32", login(100), "login-rate", ExcludeProtected},
		"protected_before_the_proxy": {"10.0.0.1/32", login(100), "login-rate", ExcludeProtected},
	} {
		t.Run(name, func(t *testing.T) {
			b := loadedBlock(t, "trusted_hops: 0", "trusted_hops: 1",
				"trusted_proxies: []", "trusted_proxies: [203.0.113.250/32, 10.0.0.1/32]",
				"  - 192.0.2.0/24\n", "  - 192.0.2.0/24\n  - 2001:db8:0:9::5/128\n")
			got := b.Judge([]block.Client{client(c.prefix, c.counts...)})
			switch {
			case c.check == "":
				if len(got) != 0 {
					t.Errorf("%+v", got)
				}
			case len(got) != 1 || got[0].Check != c.check || got[0].Exclude != c.exclude:
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestJudgeBlockOrderAndReason(t *testing.T) {
	b := loadedBlock(t)
	n := func(v int64) []block.Count { return []block.Count{{Requests: v, Errors: v}, {}, {}} }
	got := b.Judge([]block.Client{
		client("203.0.113.9/32", n(150)...), client("203.0.113.1/32", n(120)...),
		client("203.0.113.3/32", n(200)...), client("198.51.100.1/32", n(150)...),
	})
	var order []string
	for _, g := range got {
		order = append(order, g.Prefix.Addr().String())
	}
	if want := []string{"203.0.113.3", "198.51.100.1", "203.0.113.9", "203.0.113.1"}; !slices.Equal(order, want) {
		t.Errorf("%v", order)
	}
	from, to := b.Range(time.Date(2026, 12, 28, 1, 0, 30, 0, time.UTC))
	want := "2026-12-28T00:55:00Z부터 5m0s, login-rate: 요청 200, 4xx 200(block-abuse@" + b.Version + ")"
	if r := b.Reason(got[0], from, to); r != want {
		t.Errorf("%s", r)
	}
}
