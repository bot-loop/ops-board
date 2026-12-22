package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 28, 1, 0, 42, 0, time.UTC)

func TestRun(t *testing.T) {
	out := filepath.Join(t.TempDir(), "new", "access.jsonl")
	args := []string{"--out", out, "--seed", "1", "--hops", "1", "--forged-xff", "192.0.2.1"}
	if code := run(args, now, io.Discard); code != 0 {
		t.Fatalf("code = %d", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	logins := 0
	for line := range strings.Lines(string(data)) {
		if !strings.Contains(line, `"path":"/login"`) {
			continue
		}
		logins++
		if !strings.Contains(line, `"xff":"192.0.2.1,203.0.113.7,10.0.0.1"`) || !strings.Contains(line, `"status":401`) {
			t.Fatalf("login 줄 = %s", line)
		}
	}
	if logins != 200 {
		t.Errorf("login 줄 = %d; want 200", logins)
	}
	// --end가 없으면 지금 시각의 분에서 끝남. 공격의 첫 요청은 창의 시작
	if !strings.Contains(string(data), `"time":"2026-12-28T00:55:00Z"`) || strings.Contains(string(data), `"time":"2026-12-28T01:00`) {
		t.Error("창이 [00:55, 01:00)이 아님")
	}
}

func TestRunEnd(t *testing.T) {
	out := filepath.Join(t.TempDir(), "access.jsonl")
	args := []string{"--out", out, "--end", "2026-12-20T10:00:00Z", "--window", "1m", "--normal", "0", "--requests", "1"}
	if code := run(args, now, io.Discard); code != 0 {
		t.Fatalf("code = %d", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"time":"2026-12-20T09:59:00Z","peer":"203.0.113.7","xff":"203.0.113.7","path":"/login","status":401}` + "\n"
	if string(data) != want {
		t.Errorf("파일 = %q; want %q", data, want)
	}
}

func TestRunErrors(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "access.jsonl")
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		code int
	}{
		{"no_out", nil, 2},
		{"unknown_flag", []string{"--out", out, "--nope"}, 2},
		{"extra_argument", []string{"--out", out, "x"}, 2},
		{"bad_end", []string{"--out", out, "--end", "today"}, 2},
		{"bad_attacker", []string{"--out", out, "--attacker", "host"}, 2},
		{"bad_option", []string{"--out", out, "--hops", "3"}, 2},
		{"parent_is_file", []string{"--out", filepath.Join(file, "a.jsonl")}, 1},
		{"out_is_directory", []string{"--out", dir}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr strings.Builder
			if code := run(tt.args, now, &stderr); code != tt.code || stderr.Len() == 0 {
				t.Errorf("code = %d, stderr = %q; want %d", code, stderr.String(), tt.code)
			}
		})
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("인자 오류인데 파일이 생김: %v", err)
	}
}
