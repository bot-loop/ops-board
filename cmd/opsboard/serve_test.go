package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func serveArgs(db string, more ...string) []string {
	return append([]string{"serve", "--addr", "127.0.0.1:0", "--db", db, "--state-db", stateDB(db),
		"--collect-rules", collectRuleFile}, more...)
}

var listening = regexp.MustCompile(`http://127\.0\.0\.1:\d+/`)

// startServe는 화면을 띄워 주소를 돌려준다. 테스트가 끝날 때 멈추고 종료 코드 0을 확인한다.
func startServe(t *testing.T, args []string) (string, *syncBuffer) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stderr := &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, args, env{Stdout: io.Discard, Stderr: stderr,
			Now: func() time.Time { return now }, Getenv: func(string) string { return "" }})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case code := <-done:
			if code != exitOK {
				t.Errorf("종료 코드 %d: %s", code, stderr)
			}
		case <-time.After(10 * time.Second):
			t.Error("닫히지 않음")
		}
	})
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if url := listening.FindString(stderr.String()); url != "" {
			return url, stderr
		}
		if time.Now().After(deadline) {
			t.Fatalf("주소 없음: %s", stderr)
		}
	}
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

func TestServeShowsStores(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	markCollected(t, db, now.Add(-10*time.Minute))
	out := filepath.Join(t.TempDir(), "candidates.json")
	got := runAt(t, now, args(db, "2026-12-21", "--out", out)...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	fp := openCandidates(t, stateDB(db))[0].Fingerprint
	alerts := newAlertsFile(t)
	alerts.fire(t, "resolved-subject", alert.Page, 1)
	alerts.store(t, func(s *alert.Store) error {
		return s.Observe(t.Context(), []alert.Signal{{RuleID: "slo-burn", RuleVersion: "v1", Subject: "open-subject",
			State: alert.Firing, Severity: alert.Page, Code: "burn_1h_5m"}}, now)
	})

	// 화면의 시각보다 뒤에 해제된 발생도 열린 알림이 아니다.
	later := alert.Signal{RuleID: "slo-burn", RuleVersion: "v1", Subject: "later-subject",
		State: alert.Firing, Severity: alert.Page, Code: "burn_1h_5m"}
	alerts.store(t, func(s *alert.Store) error {
		if err := s.Observe(t.Context(), []alert.Signal{later}, now); err != nil {
			return err
		}
		later.State = alert.OK
		return s.Observe(t.Context(), []alert.Signal{later}, now.Add(time.Minute))
	})

	url, _ := startServe(t, serveArgs(db, "--alerts-db", alerts.path, "--candidates", out))
	code, list := get(t, url)
	if code != http.StatusOK || !strings.Contains(list, "/candidate/"+fp) || !strings.Contains(list, "GET /x") ||
		!strings.Contains(list, "open-subject") || strings.Contains(list, "resolved-subject") ||
		strings.Contains(list, "later-subject") ||
		!strings.Contains(list, "<p>정상</p>") {
		t.Errorf("%d %s", code, list)
	}
	code, detail := get(t, url+"candidate/"+fp)
	if code != http.StatusOK || !strings.Contains(detail, "not_requested") || !strings.Contains(detail, "2026-12-22T00:30:00Z") ||
		!strings.Contains(detail, "<td>open</td>") {
		t.Errorf("%d %s", code, detail)
	}
	if code, _ := get(t, url+"candidate/"+strings.Repeat("0", 64)); code != http.StatusNotFound {
		t.Error(code)
	}
	// 파일이 없으면 근거 없음이다.
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if code, detail := get(t, url+"candidate/"+fp); code != http.StatusOK || !strings.Contains(detail, "근거 없음") {
		t.Errorf("%d %s", code, detail)
	}
	if err := os.WriteFile(out, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, detail := get(t, url+"candidate/"+fp); code != http.StatusInternalServerError || strings.Contains(detail, out) {
		t.Errorf("%d %s", code, detail)
	}
}

func TestServeMissingStores(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "none.db")
	url, stderr := startServe(t, serveArgs(db))
	code, body := get(t, url)
	if code != http.StatusInternalServerError || strings.Contains(body, dir) {
		t.Errorf("%d %s", code, body)
	}
	if !strings.Contains(stderr.String(), db) {
		t.Errorf("stderr에 원인 없음: %s", stderr)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("파일이 생김: %v %v", entries, err)
	}
}

// 잘못 준 알림 저장소 경로는 파일을 만들지 않고 오류다. 빈 파일이 생기면 알림 없음으로 보인다.
func TestServeOpensAlertsReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.db")
	l := loader{o: serveOptions{alertsDB: path}, now: func() time.Time { return now }}
	if open, err := l.openAlerts(t.Context()); err == nil {
		t.Errorf("없는 저장소를 읽음: %v", open)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("파일이 생김: %v", err)
	}
}

func TestServeShowsUnreadableCollect(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	candidatesRun(t, db, "2026-12-21")
	url, _ := startServe(t, serveArgs(db, "--db", filepath.Join(t.TempDir(), "none.db")))
	if code, body := get(t, url); code != http.StatusOK || !strings.Contains(body, "수집 상태를 읽지 못함") {
		t.Errorf("%d %s", code, body)
	}
}

func TestServeRejectsAddr(t *testing.T) {
	for name, addr := range map[string]string{"all_interfaces": "0.0.0.0:0", "localhost": "localhost:0", "ipv6": "[::1]:0"} {
		t.Run(name, func(t *testing.T) {
			// 검사가 빠지면 서버가 뜨므로 시간 제한으로 끝낸다.
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var stderr bytes.Buffer
			code := run(ctx, serveArgs("x.db", "--addr", addr), env{Stdout: io.Discard, Stderr: &stderr,
				Now: func() time.Time { return now }, Getenv: func(string) string { return "" }})
			if code != exitUsage {
				t.Errorf("종료 코드 %d: %s", code, stderr.String())
			}
		})
	}
}

func TestServeUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"no_addr":       {"serve", "--db", "x.db", "--state-db", "s.db", "--collect-rules", collectRuleFile},
		"no_db":         {"serve", "--addr", "127.0.0.1:0", "--state-db", "s.db", "--collect-rules", collectRuleFile},
		"no_state_db":   {"serve", "--addr", "127.0.0.1:0", "--db", "x.db", "--collect-rules", collectRuleFile},
		"no_rules":      {"serve", "--addr", "127.0.0.1:0", "--db", "x.db", "--state-db", "s.db"},
		"bad_rules":     serveArgs("x.db", "--collect-rules", "none.yaml"),
		"timeout":       serveArgs("x.db", "--timeout", "1m"),
		"positional":    serveArgs("x.db", "extra"),
		"proposal_base": serveArgs("x.db", "--proposal-base", "javascript:alert(1)"),
	} {
		t.Run(name, func(t *testing.T) {
			// 검사가 빠지면 서버가 뜨므로 시간 제한으로 끝낸다.
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			code := run(ctx, args, env{Stdout: &stdout, Stderr: &stderr,
				Now: func() time.Time { return now }, Getenv: func(string) string { return "" }})
			if code != exitUsage || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("종료 코드 %d, stdout %q, stderr %q", code, &stdout, &stderr)
			}
		})
	}
}
