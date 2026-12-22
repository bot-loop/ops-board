package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testScenario = `service: s
endpoints:
  - {method: GET, route: "/health"}
  - {method: POST, route: "/orders/{id}"}
  - {method: GET, route: "/files/{rest...}"}
  - {method: GET, route: "/exact/{$}"}
`

func writeScenario(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scenario.yaml")
	if err := os.WriteFile(path, []byte(testScenario), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func load(t *testing.T, handler http.HandlerFunc, rps, duration string) (code int, stdout, stderr string) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	var out, errOut strings.Builder
	code = run(context.Background(), []string{
		"--scenario", writeScenario(t), "--target", server.URL, "--rps", rps, "--duration", duration,
	}, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestLoadCallsEndpointsInTurn(t *testing.T) {
	var mu sync.Mutex
	var got []string
	began := time.Now()
	code, stdout, stderr := load(t, func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r.Method+" "+r.URL.Path)
	}, "20", "400ms")
	if code != 0 || stderr != "" {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	// 8번을 50ms 간격으로 보내면 마지막 요청은 350ms 뒤다.
	if d := time.Since(began); d < 350*time.Millisecond {
		t.Errorf("걸린 시간 = %v", d)
	}
	want := []string{
		"GET /health", "POST /orders/1", "GET /files/1", "GET /exact/",
		"GET /health", "POST /orders/2", "GET /files/2", "GET /exact/",
	}
	if !slices.Equal(got, want) {
		t.Errorf("요청 = %v", got)
	}
	wantOut := "GET /health requests=2 failures=0\nPOST /orders/{id} requests=2 failures=0\n" +
		"GET /files/{rest...} requests=2 failures=0\nGET /exact/{$} requests=2 failures=0\n"
	if stdout != wantOut {
		t.Errorf("stdout = %q", stdout)
	}
}

func TestLoadReportsFailures(t *testing.T) {
	code, stdout, stderr := load(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/orders/"):
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasPrefix(r.URL.Path, "/files/"):
			// 따라가면 200이 되는 리다이렉트도 실패다.
			http.Redirect(w, r, "/health", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/exact/"):
			panic(http.ErrAbortHandler) // 응답 없이 연결을 끊음
		}
	}, "100", "80ms")
	if code != 1 {
		t.Errorf("exit = %d", code)
	}
	wantOut := "GET /health requests=2 failures=0\nPOST /orders/{id} requests=2 failures=2\n" +
		"GET /files/{rest...} requests=2 failures=2\nGET /exact/{$} requests=2 failures=2\n"
	if stdout != wantOut {
		t.Errorf("stdout = %q", stdout)
	}
	if !strings.Contains(stderr, "500 Internal Server Error") || !strings.Contains(stderr, "302 Found") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestLoadStopsSendingOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		cancel()
		time.Sleep(100 * time.Millisecond)
	}))
	defer server.Close()
	var out, errOut strings.Builder
	code := run(ctx, []string{
		"--scenario", writeScenario(t), "--target", server.URL, "--rps", "1", "--duration", "1m",
	}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "GET /health requests=1 failures=0\nPOST /orders/{id} requests=0") {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
}

func TestLoadRejectsArguments(t *testing.T) {
	good := writeScenario(t)
	args := func(file, target, rps, duration string) []string {
		return []string{"--scenario", file, "--target", target, "--rps", rps, "--duration", duration}
	}
	const target = "http://127.0.0.1:20080"
	tests := []struct {
		name, want string
		args       []string
	}{
		{"missing_args", "필요", []string{"--scenario", good}},
		{"extra_arg", "필요", append(args(good, target, "1", "1s"), "more")},
		{"remote", "127.0.0.1", args(good, "http://192.0.2.1:80", "1", "1s")},
		{"localhost", "127.0.0.1", args(good, "http://localhost:20080", "1", "1s")},
		{"no_scheme", "--target", args(good, "127.0.0.1:20080", "1", "1s")},
		{"with_path", "형식", args(good, target+"/x", "1", "1s")},
		{"negative_rps", "--rps", args(good, target, "-1", "1s")},
		{"large_rps", "--rps", args(good, target, "1001", "1s")},
		{"negative_duration", "--duration", args(good, target, "1", "-1s")},
		{"nothing_to_send", "하나도 없음", args(good, target, "1", "500ms")},
		{"missing_file", "no such file", args(good+".none", target, "1", "1s")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut strings.Builder
			if code := run(context.Background(), tt.args, &out, &errOut); code != 2 {
				t.Errorf("exit = %d", code)
			}
			if !strings.Contains(errOut.String(), tt.want) || out.Len() != 0 {
				t.Errorf("stdout = %q, stderr = %q", out.String(), errOut.String())
			}
		})
	}
}
