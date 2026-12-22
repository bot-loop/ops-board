package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

type result struct {
	code           int
	stdout, stderr string
}

func runAt(t *testing.T, now time.Time, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, env{Stdout: &stdout, Stderr: &stderr,
		Now: func() time.Time { return now }, Getenv: func(string) string { return "" }})
	return result{code, stdout.String(), stderr.String()}
}

func TestCandidatesUsage(t *testing.T) {
	full := args("x.db", "latest")
	for name, args := range map[string][]string{
		"no_command":      nil,
		"unknown_command": {"collect"},
		"no_db":           {"candidates", "--rules", "r.yaml", "--date", "latest", "--state-db", "s.db"},
		"no_rules":        {"candidates", "--db", "x.db", "--date", "latest", "--state-db", "s.db"},
		"no_date":         {"candidates", "--db", "x.db", "--rules", "r.yaml", "--state-db", "s.db"},
		"no_state_db":     {"candidates", "--db", "x.db", "--rules", "r.yaml", "--date", "latest"},
		"unknown_flag":    append(full[:len(full):len(full)], "--nope"),
		"positional":      append(full[:len(full):len(full)], "extra"),
		"timeout":         append(full[:len(full):len(full)], "--timeout", "0s"),
		"no_bot_version":  append(full[:len(full):len(full)], "--bot-version", ""),
		"no_trigger":      append(full[:len(full):len(full)], "--trigger", ""),
		"no_data_scope":   append(full[:len(full):len(full)], "--data-scope", ""),
		"no_spans_out":    append(full[:len(full):len(full)], "--spans-out", ""),
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, args...)
			if got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, "candidates") {
				t.Fatalf("%+v", got)
			}
		})
	}
}
