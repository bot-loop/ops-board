package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/bot-record/record"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/rules"
)

// spans는 실행 기록 파일의 줄을 읽는다. 숫자는 정수로 바꾼다. 파일이 없으면 nil이다.
func spans(t *testing.T, path string) []record.Span {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []record.Span
	for line := range strings.Lines(string(b)) {
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		var s record.Span
		if err := dec.Decode(&s); err != nil {
			t.Fatal(err)
		}
		for k, v := range s {
			if n, ok := v.(json.Number); ok {
				i, err := n.Int64()
				if err != nil {
					t.Fatalf("%s: %v", k, err)
				}
				s[k] = i
			}
		}
		out = append(out, s)
	}
	return out
}

func oneSpan(t *testing.T, path string) record.Span {
	t.Helper()
	got := spans(t, path)
	if len(got) != 1 {
		t.Fatalf("span %d개", len(got))
	}
	return got[0]
}

func loadedRule(t *testing.T) rules.Slow {
	t.Helper()
	r, err := loadRule(ruleFile)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantAttrs(t *testing.T, s record.Span, want map[string]any) {
	t.Helper()
	for k, v := range want {
		if s[k] != v {
			t.Errorf("%s = %#v, want %#v", k, s[k], v)
		}
	}
}

func TestSpanRoundTrip(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	got := runAt(t, now, args(db, "latest")...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	s := oneSpan(t, spansFile(db))
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	out := decode(t, got.stdout)
	wantAttrs(t, s, map[string]any{
		"bot.id": "ops-board", "bot.version": "test", "bot.trigger": "schedule", "bot.data_scope": "internal",
		"bot.task_key": "slow-candidates:2026-12-21", "bot.execution_status": "success",
		"bot.rule_id": loadedRule(t).ID, "bot.rule_version": loadedRule(t).Version,
		"bot.output_ref":        fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(got.stdout))),
		"bot.ops_board.command": "candidates", "bot.ops_board.candidates": int64(1), "bot.ops_board.new": int64(1),
		"bot.ops_board.returned": int64(0), "bot.ops_board.suppressed": int64(0), "bot.ops_board.issued": int64(0),
		"bot.ops_board.evidence_missing": int64(1),
		"bot.ops_board.fingerprints":     out.Candidates[0].Fingerprint,
	})

	// 같은 날짜를 다시 실행해도 task_key는 같고 줄이 늘어남
	if got := runAt(t, now, args(db, "2026-12-21")...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	if all := spans(t, spansFile(db)); len(all) != 2 || all[1]["bot.task_key"] != s["bot.task_key"] {
		t.Errorf("spans = %v", all)
	}
}

func TestSpanCounts(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400}, load{"b", "/y", workdays, 400}, load{"c", "/gone", workdays[:9], 10})
	known := file(t, "known.json", `{"schema":"ops-board.known_issues.v1","as_of":"2026-12-22T00:10:00Z",
		"endpoints":[{"id":"endpoint:b/GET /y","ref":"proposal:01HX"}]}`)
	if got := runAt(t, now, args(db, "latest", "--known", known)...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	wantAttrs(t, oneSpan(t, spansFile(db)), map[string]any{
		"bot.ops_board.candidates": int64(1), "bot.ops_board.issued": int64(1), "bot.ops_board.stopped": int64(1),
		"bot.ops_board.undecided": int64(0),
	})
}

func TestCacheCostSpan(t *testing.T) {
	db := cacheDB(t, map[string]int{"item:": 120, "user:": 50})
	got := runAt(t, now, costArgs(db)...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	wantAttrs(t, oneSpan(t, spansFile(db)), map[string]any{
		"bot.task_key": "cache-cost:2026-12-21T00:00:00Z/2026-12-22T00:00:00Z", "bot.execution_status": "success",
		"bot.rule_id": loadedRule(t).ID, "bot.output_ref": fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(got.stdout))),
		"bot.ops_board.command": "cache-cost", "bot.ops_board.prefixes": int64(2),
		"bot.ops_board.unmapped": int64(1), "bot.ops_board.evidence_missing": int64(2),
	})
}

func TestSpanStatus(t *testing.T) {
	release := make(chan struct{})
	tempo := server(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	full := database(t, load{"a", "/x", workdays, 400})
	// 판정 날짜(21일)의 자료가 없음
	empty := database(t, load{"a", "/x", workdays[:9], 400})
	for name, c := range map[string]struct {
		db     string
		args   []string
		code   int
		status string
	}{
		"undecidable": {empty, args(empty, "2026-12-21"), exitUndecidable, "undecidable"},
		// 상태를 저장한 뒤의 시간 초과는 결과를 내고, 기록에는 timeout으로 남긴다.
		"timeout": {full, args(full, "latest", "--tempo", tempo, "--timeout", "2s"), exitOK, "timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, c.args...)
			if got.code != c.code {
				t.Fatalf("%+v", got)
			}
			wantAttrs(t, oneSpan(t, spansFile(c.db)), map[string]any{"bot.execution_status": c.status})
		})
	}
}

func TestCandidatesRecordsFailure(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	missing := filepath.Join(t.TempDir(), "missing.db")
	for name, c := range map[string]struct {
		args []string
		code int
		task string
	}{
		"missing_db": {args(missing, "latest"), exitFail, "slow-candidates:2026-12-21"},
		"weekend":    {args(db, "2026-12-20"), exitUsage, "slow-candidates:2026-12-20"},
		"cache_cost": {costArgs(missing), exitFail, "cache-cost:2026-12-21T00:00:00Z/2026-12-22T00:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "spans.jsonl")
			got := runAt(t, now, append(c.args, "--spans-out", path)...)
			if got.code != c.code || got.stdout != "" {
				t.Fatalf("%+v", got)
			}
			s := oneSpan(t, path)
			wantAttrs(t, s, map[string]any{"bot.execution_status": "failure", "bot.task_key": c.task})
			for _, k := range []string{"bot.output_ref", "bot.ops_board.candidates", "bot.ops_board.prefixes"} {
				if v, ok := s[k]; ok {
					t.Errorf("%s = %v", k, v)
				}
			}
		})
	}
}

// 인자와 규칙 파일의 오류는 실행 전이라 기록하지 않는다.
func TestNoSpanBeforeRun(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	for name, c := range map[string]struct {
		args []string
		msg  string
	}{
		"bad_trigger":    {args(db, "latest", "--trigger", "cron"), "bot.trigger"},
		"bad_data_scope": {args(db, "latest", "--data-scope", "public"), "bot.data_scope"},
		"bad_date":       {args(db, "yesterday"), "날짜"},
		"missing_rule":   {args(db, "latest", "--rules", "nope.yaml"), "규칙 파일"},
		"cache_trigger":  {costArgs(db, "--trigger", "cron"), "bot.trigger"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, c.args...)
			if got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, c.msg) {
				t.Fatalf("%+v", got)
			}
			if _, err := os.Stat(spansFile(db)); !os.IsNotExist(err) {
				t.Errorf("기록을 남김: %v", err)
			}
			if _, err := os.Stat(stateDB(db)); !os.IsNotExist(err) {
				t.Errorf("상태 저장소를 만듦: %v", err)
			}
		})
	}
}

func TestCandidatesSpanWriteFailure(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	outPath := filepath.Join(t.TempDir(), "out.json")
	for name, c := range map[string]struct {
		args []string
		msg  string
	}{
		"stdout": {args(db, "latest", "--spans-out", t.TempDir()), "실행 기록"},
		"out":    {args(db, "latest", "--spans-out", t.TempDir(), "--out", outPath), "실행 기록"},
		// 실행도 실패하고 기록도 못 남기면 두 오류를 모두 쓴다
		"failed_run": {args(db, "2026-12-20", "--spans-out", t.TempDir()), "업무일"},
		"cache_cost": {costArgs(cacheDB(t, map[string]int{"item:": 120}), "--spans-out", t.TempDir()), "실행 기록"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, c.args...)
			if got.code != exitRecord || got.stdout != "" || !strings.Contains(got.stderr, c.msg) ||
				!strings.Contains(got.stderr, "실행 기록") {
				t.Fatalf("%+v", got)
			}
		})
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Errorf("결과를 씀: %v", err)
	}
}

func TestSpanOmitsRoutes(t *testing.T) {
	db := database(t, load{"svc-secret", "/route-secret", workdays, 400}, load{"svc-secret", "/gone-secret", workdays[:9], 10})
	if got := runAt(t, now, args(db, "latest")...); got.code != exitOK || !strings.Contains(got.stdout, "route-secret") {
		t.Fatalf("%+v", got)
	}
	b, err := os.ReadFile(spansFile(db))
	if err != nil || strings.Contains(string(b), "secret") {
		t.Fatalf("%s %v", b, err)
	}
}

func TestSpanLatency(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	clock := now
	var stderr strings.Builder
	code := run(t.Context(), args(db, "latest"), env{Stdout: &stderr, Stderr: &stderr,
		Now:    func() time.Time { clock = clock.Add(time.Second); return clock },
		Getenv: func(string) string { return "" }})
	if code != exitOK {
		t.Fatal(stderr.String())
	}
	if v, _ := oneSpan(t, spansFile(db))["bot.latency_ms"].(int64); v != 1000 {
		t.Errorf("latency = %d", v)
	}
}

// 지문은 새로 나왔거나 되돌아온 후보만 남긴다.
func TestSummarizeCandidates(t *testing.T) {
	ok := evidence.Evidence{Status: evidence.StatusOK}
	counts, fingerprints := summarizeCandidates(candidatesOutput{
		Candidates: []outputEndpoint{
			{Fingerprint: "new", New: true, Evidence: ok},
			{Fingerprint: "old", Evidence: evidence.Evidence{Status: evidence.StatusNoSample}},
			{Fingerprint: "back", Returned: true, Evidence: ok},
		},
		Excluded:  []outputExcluded{{Reason: "suppressed"}, {Reason: "suppressed"}, {Reason: "issued"}},
		Undecided: 4,
		Stopped:   []outputStopped{{}},
	})
	want := map[string]int64{"candidates": 3, "new": 1, "returned": 1, "suppressed": 2, "issued": 1,
		"undecided": 4, "stopped": 1, "evidence_missing": 1}
	if !maps.Equal(counts, want) || !slices.Equal(fingerprints, []string{"new", "back"}) {
		t.Errorf("counts = %v, fingerprints = %v", counts, fingerprints)
	}
}

// after는 결과를 쓴 뒤에만 부르고, 실패하면 종료 코드 4다.
func TestRecordedAfter(t *testing.T) {
	run := recordFlags{botVersion: "test", trigger: "schedule", dataScope: "internal"}.run("collect")
	run.TaskKey = "collect:t"
	counts := map[string]int64{"files": 0, "documents": 0, "duplicate_documents": 0, "spans": 0, "accepted": 0, "rejected": 0,
		"export_rows": 0, "empty_windows": 0}
	var stdout, stderr strings.Builder
	spanFile := filepath.Join(t.TempDir(), "spans.jsonl")
	code := recorded(t.Context(), env{Stdout: &stdout, Stderr: &stderr, Now: time.Now}, run, spanFile, "",
		func(context.Context) (outcome, error) {
			return outcome{code: exitProblem, body: []byte("body"), counts: counts, after: func(context.Context) error {
				if stdout.String() != "body" {
					t.Errorf("결과보다 먼저 부름: %q", stdout.String())
				}
				return errors.New("after 실패")
			}}, nil
		})
	if code != exitRecord || !strings.Contains(stderr.String(), "after 실패") {
		t.Errorf("%d %s", code, stderr.String())
	}
	wantAttrs(t, oneSpan(t, spanFile), map[string]any{"bot.execution_status": "failure"})
}

func TestExecutionStatus(t *testing.T) {
	for _, c := range []struct {
		code int
		err  error
		want string
	}{
		{exitOK, nil, "success"}, {exitFail, nil, "failure"}, {exitFail, errors.New("x"), "failure"},
		{exitProblem, nil, "failure"}, {exitUndecidable, nil, "undecidable"},
	} {
		if got := executionStatus(c.code, c.err, nil); got != c.want {
			t.Errorf("%d %v: %s", c.code, c.err, got)
		}
	}
}
