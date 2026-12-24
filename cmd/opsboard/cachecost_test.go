package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/sketch"
)

const ownersFile = "../../rules/cache-owners.yaml"

// cacheDB는 접두사마다 적중 9건(2ms)과 미스 3건(missMS)을 2026-12-21 01시 창에 넣은 저장소다.
func cacheDB(t *testing.T, missMS map[string]int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.db")
	s, err := sketch.Open(t.Context(), path, sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 12, 21, 1, 1, 0, 0, time.UTC)
	var spans []string
	for prefix, miss := range missMS {
		for i := range 12 {
			hit, ms := i >= 3, 2
			if !hit {
				ms = miss
			}
			spans = append(spans, fmt.Sprintf(`{"traceId":"t","spanId":"%s%d","kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
				`"attributes":[{"key":"opsboard.cache.key_prefix","value":{"stringValue":%q}},{"key":"opsboard.cache.hit","value":{"boolValue":%t}}]}`,
				prefix, i, end.Add(-time.Duration(ms)*time.Millisecond).UnixNano(), end.UnixNano(), prefix, hit))
		}
	}
	doc := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"demo-shop"}}]},"scopeSpans":[{"spans":[` +
		strings.Join(spans, ",") + `]}]}]}`
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(doc), now); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func costArgs(db string, more ...string) []string {
	out := append([]string{"cache-cost", "--db", db, "--rules", ruleFile, "--owners", ownersFile,
		"--from", "2026-12-21T00:00:00Z", "--to", "2026-12-22T00:00:00Z"}, recordArgs(db)...)
	return append(out, more...)
}

func TestCacheCostOutput(t *testing.T) {
	got := runAt(t, now, costArgs(cacheDB(t, map[string]int{"item:": 120}))...)
	want := `{"schema":"ops-board.cache_cost.v1","from":"2026-12-21T00:00:00Z","to":"2026-12-22T00:00:00Z",` +
		`"rejected":{"no_service":0,"bad_prefix":0,"no_hit":0,"key_limit":0},` +
		`"prefixes":[{"service":"demo-shop","key_prefix":"item:","hits":9,"misses":3,"cost_ms":354,"hit_baseline":"hour",` +
		`"repository":"bot-loop/ops-board","path":"local/demo","critical_path":{"status":"not_requested","checked":0,"on_path":0},` +
		`"hours":[{"window_start":"2026-12-21T01:00:00Z","hits":9,"misses":3,"cost_ms":354}]}]}` + "\n"
	if got.code != exitOK || got.stdout != want || got.stderr != "" {
		t.Fatalf("%+v", got)
	}
}

func TestCacheCostUnmappedOwner(t *testing.T) {
	got := runAt(t, now, costArgs(cacheDB(t, map[string]int{"user:": 120}))...)
	if got.code != exitOK || !strings.Contains(got.stdout, `"repository":null,"path":null`) {
		t.Fatalf("%+v", got)
	}
}

func TestCacheCostNoSpans(t *testing.T) {
	got := runAt(t, now, costArgs(database(t))...)
	if got.code != exitOK || !strings.Contains(got.stdout, `"prefixes":[]`) || !strings.Contains(got.stderr, "캐시 span 없음") {
		t.Fatalf("%+v", got)
	}
}

func statusesOf(t *testing.T, s string) string {
	t.Helper()
	var out struct {
		Prefixes []struct {
			Prefix string `json:"key_prefix"`
			Path   struct {
				Status          string
				Checked, OnPath int
			} `json:"critical_path"`
		}
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	var list []string
	for _, p := range out.Prefixes {
		list = append(list, fmt.Sprintf("%s=%s,%d", p.Prefix, p.Path.Status, p.Path.Checked))
	}
	return strings.Join(list, " ")
}

func TestCacheCostCriticalPath(t *testing.T) {
	db := cacheDB(t, map[string]int{"item:": 120, "user:": 50})
	var limits []string
	// 가짜 Tempo의 trace에는 검색에 걸린 span이 루트로 들어 있다.
	ok := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			limits = append(limits, r.URL.Query().Get("limit"))
			_, _ = w.Write([]byte(`{"traces":[{"traceID":"1","spanSets":[{"spans":[{"spanID":"00f067aa0ba902b7","durationNanos":"5"}]}]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"trace":{"resourceSpans":[{"scopeSpans":[{"spans":[{"spanId":"00f067aa0ba902b7","startTimeUnixNano":"1","endTimeUnixNano":"9"}]}]}]}}`))
	})
	got := runAt(t, now, costArgs(db, "--tempo", ok, "--top", "1")...)
	if s := statusesOf(t, got.stdout); got.code != exitOK || s != "item:=ok,1 user:=skipped,0" {
		t.Fatalf("%s %+v", s, got)
	}
	if !strings.Contains(got.stdout, `"checked":1,"on_path":1`) || len(limits) != 1 || limits[0] != "3" {
		t.Errorf("limits = %v: %s", limits, got.stdout)
	}

	empty := server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"traces":[]}`)) })
	got = runAt(t, now, costArgs(db, "--tempo", empty)...)
	if s := statusesOf(t, got.stdout); s != "item:=no_sample,0 user:=no_sample,0" {
		t.Errorf("%s %+v", s, got)
	}

	broken := server(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	got = runAt(t, now, costArgs(db, "--tempo", broken)...)
	if s := statusesOf(t, got.stdout); got.code != exitOK || s != "item:=unavailable,0 user:=unavailable,0" ||
		!strings.Contains(got.stderr, "http_500") {
		t.Errorf("%s %+v", s, got)
	}
}

func TestCacheCostExitCodes(t *testing.T) {
	db := cacheDB(t, map[string]int{"item:": 120})
	missing := filepath.Join(t.TempDir(), "missing.db")
	dup := file(t, "o.yaml", "schema: ops-board.cache_owners.v1\nowners:\n"+
		strings.Repeat(`  - {service: a, key_prefix: "k:", repository: o/r, path: p}`+"\n", 2))
	// 뒤에 준 같은 인자가 앞의 값을 덮는다.
	for name, c := range map[string]struct {
		args []string
		code int
		msg  string
	}{
		"missing_db":   {costArgs(missing), exitFail, "missing.db"},
		"corrupt_db":   {costArgs(file(t, "c.db", strings.Repeat("x", 200))), exitFail, "sketch"},
		"owners_dup":   {costArgs(db, "--owners", dup), exitUsage, "cache_owners"},
		"no_owners":    {costArgs(db, "--owners", missing), exitUsage, "대응 파일"},
		"no_rule":      {costArgs(db, "--rules", missing), exitUsage, "규칙 파일"},
		"bad_time":     {costArgs(db, "--from", "2026-12-21"), exitUsage, "--from"},
		"not_on_hour":  {costArgs(db, "--from", "2026-12-21T00:30:00Z"), exitUsage, "시간 범위"},
		"reversed":     {costArgs(db, "--from", "2026-12-22T00:00:00Z"), exitUsage, "시간 범위"},
		"open_window":  {costArgs(db, "--to", "2026-12-22T01:00:00Z"), exitUsage, "닫힌 창"},
		"no_from":      {costArgs(db, "--from", ""), exitUsage, "사용법"},
		"top_zero":     {costArgs(db, "--top", "0"), exitUsage, "사용법"},
		"positional":   {costArgs(db, "extra"), exitUsage, "사용법"},
		"token_http":   {costArgs(db, "--tempo", "ftp://x"), exitUsage, "Tempo"},
		"timeout":      {costArgs(db, "--timeout", "1ns"), exitFail, "deadline"},
		"unknown_flag": {costArgs(db, "--nope"), exitUsage, "nope"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, c.args...)
			if got.code != c.code || got.stdout != "" || !strings.Contains(got.stderr, c.msg) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// 취소로 끊긴 조회는 unavailable이 아니라 실패다.
func TestCacheCostCriticalPathStopsOnCancel(t *testing.T) {
	tempo, err := evidence.NewTempo(server(t, func(http.ResponseWriter, *http.Request) {}), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stderr bytes.Buffer
	q := evidence.CacheMissQuery{Service: "demo-shop", KeyPrefix: "item:", From: now.Add(-time.Hour), To: now, Limit: 3}
	got, err := missOnPath(ctx, tempo, q, true, false, &stderr)
	if !errors.Is(err, context.Canceled) || got != (outputOnPath{}) || stderr.Len() != 0 {
		t.Fatalf("%+v %v %s", got, err, &stderr)
	}
}

// rankWith는 요청 하나의 제한 시간을 100ms로 줄인 Tempo로 접두사 n개의 순위를 내고, 순위 순서의 임계 경로 결과를 적는다.
// 접두사는 p0:부터 비용이 큰 순서다.
func rankWith(t *testing.T, url string, n, top int) (statuses []string, stderr string) {
	t.Helper()
	miss := map[string]int{}
	for i := range n {
		miss[fmt.Sprintf("p%d:", i)] = 1000 - 100*i
	}
	o := cacheCostOptions{db: cacheDB(t, miss), rules: ruleFile, owners: ownersFile,
		from: "2026-12-21T00:00:00Z", to: "2026-12-22T00:00:00Z", top: top}
	var warnings bytes.Buffer
	e := env{Stderr: &warnings, Getenv: func(string) string { return "" }, Now: func() time.Time { return now }}
	p, err := prepareCacheCost(o, e)
	if err != nil {
		t.Fatal(err)
	}
	if p.traces, err = evidence.NewTempo(url, "", &http.Client{Timeout: 100 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	got, err := rankCacheCost(t.Context(), o, p, e)
	if err != nil || got.code != exitOK {
		t.Fatalf("%d %v", got.code, err)
	}
	var out cacheCostOutput
	if err := json.Unmarshal(got.body, &out); err != nil {
		t.Fatal(err)
	}
	for _, row := range out.Prefixes {
		statuses = append(statuses, strings.TrimSuffix(string(row.CriticalPath.Status)+":"+row.CriticalPath.Reason, ":"))
	}
	if missing := got.counts["evidence_missing"]; missing != int64(n) {
		t.Errorf("evidence_missing = %d", missing)
	}
	return statuses, warnings.String()
}

// 응답 없는 Tempo에는 접두사 3개까지만 묻는다. --top 밖은 중단 뒤에도 skipped다.
func TestCacheCostStopsAfterConsecutiveFailures(t *testing.T) {
	url, requests := hangingTempo(t)
	got, stderr := rankWith(t, url, 6, 5)
	want := []string{"unavailable", "unavailable", "unavailable", "unavailable:aborted", "unavailable:aborted", "skipped"}
	if !slices.Equal(got, want) || requests.Load() != 3 {
		t.Fatalf("요청 %d번: %v", requests.Load(), got)
	}
	if strings.Count(stderr, "경고:") != 5 || strings.Count(stderr, "확인하지 못함: aborted") != 2 {
		t.Errorf("stderr = %s", stderr)
	}
}

// 성공한 조회가 끼면 연속 실패를 처음부터 센다.
func TestCacheCostCountsOnlyConsecutiveFailures(t *testing.T) {
	var requests atomic.Int64
	url := server(t, func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 3 {
			_, _ = w.Write([]byte(`{"traces":[]}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	got, _ := rankWith(t, url, 8, 8)
	want := []string{"unavailable", "unavailable", "no_sample", "unavailable", "unavailable", "unavailable",
		"unavailable:aborted", "unavailable:aborted"}
	if !slices.Equal(got, want) || requests.Load() != 6 {
		t.Fatalf("요청 %d번: %v", requests.Load(), got)
	}
}

// 임계 경로를 확인하다 --timeout에 닿아도 순위와 그때까지 확인한 결과를 낸다. 남은 상위 접두사는 묻지 않고 timeout으로 둔다.
func TestCacheCostTimeoutKeepsRanking(t *testing.T) {
	db := cacheDB(t, map[string]int{"p0:": 400, "p1:": 300, "p2:": 200, "p3:": 100})
	release := make(chan struct{})
	var searches atomic.Int64
	// 첫 접두사에는 답하고 두 번째 검색부터 답하지 않는다.
	tempo := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/api/search":
			_, _ = w.Write([]byte(`{"trace":{"resourceSpans":[{"scopeSpans":[{"spans":[{"spanId":"00f067aa0ba902b7","startTimeUnixNano":"1","endTimeUnixNano":"9"}]}]}]}}`))
		case searches.Add(1) == 1:
			_, _ = w.Write([]byte(`{"traces":[{"traceID":"1","spanSets":[{"spans":[{"spanID":"00f067aa0ba902b7","durationNanos":"5"}]}]}]}`))
		default:
			<-release
		}
	})
	t.Cleanup(func() { close(release) }) // 서버를 닫기 전에 handler를 끝낸다

	ranking := func(stdout string) (rows []outputPrefix, paths []outputOnPath) {
		var out cacheCostOutput
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("%v: %q", err, stdout)
		}
		for _, row := range out.Prefixes {
			paths = append(paths, row.CriticalPath)
			row.CriticalPath = outputOnPath{}
			rows = append(rows, row)
		}
		return rows, paths
	}
	full := runAt(t, now, costArgs(db, "--spans-out", filepath.Join(t.TempDir(), "spans.jsonl"))...)
	wantRows, _ := ranking(full.stdout)

	got := runAt(t, now, costArgs(db, "--tempo", tempo, "--top", "3", "--timeout", "2s")...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	rows, paths := ranking(got.stdout)
	if len(rows) != 4 || !reflect.DeepEqual(rows, wantRows) {
		t.Errorf("순위 = %+v, want %+v", rows, wantRows)
	}
	cut := outputOnPath{Status: evidence.StatusUnavailable, Reason: "timeout"}
	want := []outputOnPath{{Status: evidence.StatusOK, Checked: 1, OnPath: 1}, cut, cut, {Status: evidence.StatusSkipped}}
	if !slices.Equal(paths, want) || searches.Load() != 2 {
		t.Errorf("검색 %d번: %+v", searches.Load(), paths)
	}
	if strings.Count(got.stderr, "경고:") != 2 || strings.Count(got.stderr, "확인하지 못함: timeout") != 2 {
		t.Errorf("stderr = %s", got.stderr)
	}
	wantAttrs(t, oneSpan(t, spansFile(db)), map[string]any{
		"bot.execution_status": "timeout", "bot.output_ref": fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(got.stdout))),
		"bot.ops_board.prefixes": int64(4), "bot.ops_board.evidence_missing": int64(3),
	})
}

// dueCtx는 due가 참이면 상한 초과로 답한다. 상한에 닿는 시점을 시계에 기대지 않고 정한다.
type dueCtx struct {
	context.Context
	due bool
}

func (c *dueCtx) Err() error {
	if c.due {
		return context.DeadlineExceeded
	}
	return nil
}

// lateSource는 조회하는 사이에 ctx가 상한에 닿고 err로 답하는 Tempo다.
type lateSource struct {
	evidence.Source
	ctx     *dueCtx
	err     error
	queries int
}

func (s *lateSource) CacheMissTraces(context.Context, evidence.CacheMissQuery) ([]evidence.Match, error) {
	s.queries++
	s.ctx.due = true
	return nil, s.err
}

// 상한에 닿는 순간 끝난 조회의 답은 버리지 않는다. 이미 닿은 뒤에는 연속 실패 중단보다 timeout을 먼저 적고 묻지 않는다.
func TestMissOnPathAtDeadline(t *testing.T) {
	timeout := outputOnPath{Status: evidence.StatusUnavailable, Reason: "timeout"}
	for name, c := range map[string]struct {
		due, abort bool
		err        error
		want       outputOnPath
		queries    int
	}{
		"answered":      {want: outputOnPath{Status: evidence.StatusNoSample}, queries: 1},
		"failed":        {err: errors.New("끊김"), want: timeout, queries: 1},
		"expired":       {due: true, want: timeout},
		"expired_abort": {due: true, abort: true, want: timeout},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := &dueCtx{t.Context(), c.due}
			src := &lateSource{ctx: ctx, err: c.err}
			got, err := missOnPath(ctx, src, evidence.CacheMissQuery{}, true, c.abort, io.Discard)
			if err != nil || got != c.want || src.queries != c.queries {
				t.Fatalf("%+v %v, 조회 %d번", got, err, src.queries)
			}
		})
	}
}
