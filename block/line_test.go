package block

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func logLine(path string) string {
	return `{"time":"2026-12-28T00:55:01.605Z","peer":"10.0.0.1","xff":"203.0.113.9,10.0.0.1","path":"` + path + `","status":401}`
}

func TestParseLine(t *testing.T) {
	at := time.Date(2026, 12, 28, 0, 55, 1, 605_000_000, time.UTC)
	full := func(path string) Line {
		return Line{At: at, Peer: "10.0.0.1", ForwardedFor: "203.0.113.9,10.0.0.1", Path: path, Status: 401}
	}
	long := full("")
	long.LongPath = true
	tests := []struct {
		name, data string
		want       Line
		drop       Drop
	}{
		{"full", logLine("/login"), full("/login"), ""},
		{"offset_to_utc", `{"time":"2026-12-28T09:55:01.605+09:00","peer":"10.0.0.1","xff":"203.0.113.9,10.0.0.1","path":"/","status":401}`, full("/"), ""},
		{"null_xff_and_path", `{"time":"2026-12-28T00:55:01.605Z","peer":"10.0.0.1","xff":null,"path":null,"status":0,"extra":{}}`, Line{At: at, Peer: "10.0.0.1"}, ""},
		{"double_slash", logLine("//login"), full("/login"), ""},
		{"dot_segments", logLine("/x/../login/."), full("/login"), ""},
		{"percent_encoded", logLine("/%6cogin"), full("/login"), ""},
		{"encoded_slash", logLine("/login%2fx"), full("/login/x"), ""},
		{"unescaped_once", logLine("/%256cogin"), full("/%6cogin"), ""},
		{"bad_escape_kept", logLine("/a%zz"), full("/a%zz"), ""},
		{"case_and_semicolon_kept", logLine("/Login;a=1"), full("/Login;a=1"), ""},
		{"query_removed", logLine("/login?next=/a/../b"), full("/login"), ""},
		{"fragment_removed", logLine("/login#x"), full("/login"), ""},
		{"asterisk", logLine("*"), full(""), ""},
		{"max_path", logLine("/" + strings.Repeat("a", MaxPathBytes-1)), full("/" + strings.Repeat("a", MaxPathBytes-1)), ""},
		{"long_path", logLine("/" + strings.Repeat("a", MaxPathBytes)), long, ""},
		{"long_query_only", logLine("/login?" + strings.Repeat("a", MaxPathBytes)), full("/login"), ""},

		{"null_document", `null`, Line{}, DropMalformed},
		{"array", `[]`, Line{}, DropMalformed},
		{"not_json", `GET /login`, Line{}, DropMalformed},
		{"trailing_data", logLine("/") + `{}`, Line{}, DropMalformed},
		{"status_string", `{"time":"2026-12-28T00:55:01Z","status":"200"}`, Line{}, DropMalformed},
		{"xff_array", `{"time":"2026-12-28T00:55:01Z","xff":[],"status":200}`, Line{}, DropMalformed},
		{"no_time", `{"status":200}`, Line{}, DropBadTime},
		{"not_rfc3339", `{"time":"2026-12-28 00:55:01","status":999}`, Line{}, DropBadTime},
		{"no_status", `{"time":"2026-12-28T00:55:01.605Z"}`, Line{At: at}, DropBadStatus},
		{"status_99", `{"time":"2026-12-28T00:55:01.605Z","status":99}`, Line{At: at}, DropBadStatus},
		{"status_600", `{"time":"2026-12-28T00:55:01.605Z","status":600}`, Line{At: at}, DropBadStatus},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, drop := ParseLine([]byte(tt.data))
			if got != tt.want || drop != tt.drop {
				t.Errorf("ParseLine = %+v, %q; want %+v, %q", got, drop, tt.want, tt.drop)
			}
		})
	}
}

func TestDrops(t *testing.T) {
	want := []Drop{"too_long", "malformed", "bad_time", "bad_status", "bad_address", "untrusted_proxy", "short_chain", "chain_mismatch"}
	if got := Drops(); !slices.Equal(got, want) {
		t.Errorf("Drops = %q; want %q", got, want)
	}
}
