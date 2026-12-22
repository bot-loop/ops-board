package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

const ruleFile = "../../rules/slow.yaml"

// now는 2026-12-21(월) 다음 날 09:30 KST다.
var (
	now = time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)
	kst = time.FixedZone("KST", 9*3600)
)

var workdays = []int{8, 9, 10, 11, 14, 15, 16, 17, 18, 21}

type load struct {
	service, route string
	days           []int
	ms             int
}

// database는 load마다 날짜별 16시에 50건을 넣은 저장소 파일이다.
func database(t *testing.T, loads ...load) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.db")
	s, err := sketch.Open(t.Context(), path, sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	var doc strings.Builder
	id := 0
	for _, l := range loads {
		for _, day := range l.days {
			end := time.Date(2026, 12, day, 16, 1, 0, 0, kst)
			var spans []string
			for range 50 {
				id++
				spans = append(spans, fmt.Sprintf(`{"traceId":"t","spanId":"%d","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
					`"attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":%q}}]}`,
					id, end.Add(-time.Duration(l.ms)*time.Millisecond).UnixNano(), end.UnixNano(), l.route))
			}
			fmt.Fprintf(&doc, `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":%q}}]},"scopeSpans":[{"spans":[%s]}]}]}`+"\n",
				l.service, strings.Join(spans, ","))
		}
	}
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(doc.String()), now); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func file(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// stateDB는 sketch 저장소 옆의 상태 저장소 경로다.
func stateDB(db string) string { return db + ".state" }

// spansFile은 sketch 저장소 옆의 실행 기록 경로다.
func spansFile(db string) string { return db + ".spans.jsonl" }

// recordArgs는 실행 기록을 남기는 명령의 필수 인자다.
func recordArgs(db string) []string {
	return []string{"--bot-version", "test", "--trigger", "schedule", "--data-scope", "internal", "--spans-out", spansFile(db)}
}

func args(db, date string, more ...string) []string {
	out := append([]string{"candidates", "--db", db, "--rules", ruleFile, "--date", date, "--state-db", stateDB(db)}, recordArgs(db)...)
	return append(out, more...)
}

func decode(t *testing.T, s string) candidatesJSON {
	t.Helper()
	var out candidatesJSON
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return out
}

type candidatesJSON struct {
	Schema, Date string
	Collected    bool
	KnownIssues  struct{ Checked bool } `json:"known_issues"`
	Candidates   []struct {
		ID          string  `json:"endpoint_id"`
		Level       float64 `json:"level_ms"`
		Fingerprint string
		State       string
		New         bool
		Returned    bool
		ReturnCount int `json:"return_count"`
	}
	Excluded []struct {
		ID     string `json:"endpoint_id"`
		Reason string
		Ref    string
	}
	Undecided int
	Stopped   []struct {
		ID         string `json:"endpoint_id"`
		Last       string `json:"last_request_hour"`
		ActiveDays int    `json:"active_days"`
	}
}

func (c candidatesJSON) ids() string {
	var out []string
	for _, v := range c.Candidates {
		out = append(out, v.ID)
	}
	return strings.Join(out, ",")
}

func TestCandidatesOrderAndStopped(t *testing.T) {
	db := database(t,
		load{"a", "/slow", workdays[:7], 400},
		load{"a", "/slow", workdays[7:], 100},
		load{"b", "/slower", workdays, 1200},
		load{"c", "/slow", workdays[1:], 400},
		load{"d", "/gone", workdays[:9], 10},
		load{"e", "/unknown", workdays[:6], 400},
	)
	got := runAt(t, now, args(db, "latest")...)
	if got.code != exitOK || got.stderr != "" {
		t.Fatalf("%+v", got)
	}
	out := decode(t, got.stdout)
	// level 내림차순, slow_days 내림차순, id 순서
	want := "endpoint:b/GET /slower,endpoint:c/GET /slow,endpoint:a/GET /slow"
	if out.ids() != want || out.Date != "2026-12-21" || out.Schema != candidatesSchema || !out.Collected {
		t.Fatalf("ids = %s, out = %+v", out.ids(), out)
	}
	if out.KnownIssues.Checked || out.Undecided != 1 {
		t.Errorf("out = %+v", out)
	}
	if len(out.Stopped) != 2 || out.Stopped[0].ID != "endpoint:d/GET /gone" || out.Stopped[0].ActiveDays != 9 || out.Stopped[0].Last != "2026-12-18T07:00:00Z" || out.Stopped[1].ID != "endpoint:e/GET /unknown" {
		t.Errorf("stopped = %+v", out.Stopped)
	}
	for _, s := range []string{`"excluded":[]`, `"key_limit_hours":[]`, `"p50_ms":null`, `"empty_hours":["2026-12-21T00:00:00Z"`} {
		if !strings.Contains(got.stdout, s) {
			t.Errorf("%s 없음: %s", s, got.stdout)
		}
	}
}

func TestCandidatesListsExcluded(t *testing.T) {
	db := database(t, load{"a", "/x<y>", workdays, 400}, load{"b", "/y", workdays, 400})
	known := file(t, "known.json", `{"schema":"ops-board.known_issues.v1","as_of":"2026-12-22T00:10:00Z",
		"endpoints":[{"id":"endpoint:b/GET /y","ref":"proposal:01HX"}]}`)
	outPath := filepath.Join(t.TempDir(), "candidates.json")
	got := runAt(t, now, args(db, "2026-12-21", "--known", known, "--out", outPath)...)
	if got.code != exitOK || got.stdout != "" {
		t.Fatalf("%+v", got)
	}
	// 결과 파일은 받는 쪽 계정이 그룹으로 읽는다.
	if info, err := os.Stat(outPath); err != nil || info.Mode() != 0o640 {
		t.Errorf("결과 파일 권한: %v %v", info, err)
	}
	b, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	out := decode(t, string(b))
	if !out.KnownIssues.Checked || len(out.Excluded) != 1 || out.Excluded[0].ID != "endpoint:b/GET /y" ||
		out.Excluded[0].Ref != "proposal:01HX" || out.Excluded[0].Reason != "issued" {
		t.Fatalf("out = %+v", out)
	}
	// HTML 이스케이프를 끔
	if out.ids() != "endpoint:a/GET /x<y>" || !strings.Contains(string(b), "/x<y>") {
		t.Errorf("ids = %s", out.ids())
	}
	if left, err := os.ReadDir(filepath.Dir(outPath)); err != nil || len(left) != 1 {
		t.Errorf("임시 파일이 남음: %v %v", left, err)
	}
}

func TestCandidatesExitUndecidable(t *testing.T) {
	// 판정 날짜(21일)의 자료가 없음. 앞선 날만으로는 규칙을 만족한다
	got := runAt(t, now, args(database(t, load{"a", "/x", workdays[:9], 400}), "2026-12-21")...)
	if got.code != exitUndecidable {
		t.Fatalf("%+v", got)
	}
	out := decode(t, got.stdout)
	if out.Collected || len(out.Candidates) != 0 || len(out.Stopped) != 0 || !strings.Contains(got.stdout, `"candidates":[]`) {
		t.Fatalf("out = %+v", out)
	}
}

func TestCandidatesNoCollectionKeepsState(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	if got := runAt(t, now, args(db, "2026-12-21")...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	// 같은 상태 저장소에, 판정 날짜의 자료가 없고 앞선 날은 빨라 not_satisfied인 자료를 준다.
	fast := database(t, load{"a", "/x", workdays[:9], 10})
	got := runAt(t, now, args(fast, "2026-12-21", "--state-db", stateDB(db))...)
	if got.code != exitUndecidable {
		t.Fatalf("%+v", got)
	}
	if list := stateRun(t, "list", "--state-db", stateDB(db)); len(list.Candidates) != 1 || list.Candidates[0].State != "open" {
		t.Fatalf("%+v", list)
	}
}

func TestCandidatesExitCodes(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	missing := filepath.Join(t.TempDir(), "missing.db")
	stale := file(t, "stale.json", `{"schema":"ops-board.known_issues.v1","as_of":"2026-12-20T00:00:00Z","endpoints":[]}`)
	badRule := file(t, "bad.yaml", "schema: nope\n")
	outDir := t.TempDir()
	cases := map[string]struct {
		args []string
		code int
		msg  string
	}{
		"missing_db":    {args(missing, "latest"), exitFail, "missing.db"},
		"corrupt_db":    {args(file(t, "c.db", strings.Repeat("x", 200)), "latest"), exitFail, "sketch"},
		"stale_known":   {args(db, "latest", "--known", stale), exitFail, "as_of"},
		"missing_known": {args(db, "latest", "--known", missing), exitFail, "known"},
		"bad_rule":      {args(db, "latest", "--rules", badRule), exitUsage, "schema"},
		"missing_rule":  {args(db, "latest", "--rules", missing), exitUsage, "규칙 파일"},
		"weekend":       {args(db, "2026-12-20"), exitUsage, "업무일"},
		"open_day":      {args(db, "2026-12-22"), exitUsage, "닫히지"},
		"bad_date":      {args(db, "yesterday"), exitUsage, "날짜"},
		"timeout":       {args(db, "latest", "--timeout", "1ns"), exitFail, "deadline"},
		"out_is_dir":    {args(db, "latest", "--out", outDir), exitRecord, "이름 바꾸기"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, c.args...)
			if got.code != c.code || got.stdout != "" || !strings.Contains(got.stderr, c.msg) {
				t.Fatalf("%+v", got)
			}
		})
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("없는 저장소를 만듦: %v", err)
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(outDir), ".*.tmp-*")); err != nil || len(left) != 0 {
		t.Errorf("임시 파일이 남음: %v %v", left, err)
	}
}

// evidenceRun은 token을 환경 변수로 주고 candidates를 실행한다.
func evidenceRun(t *testing.T, token string, argv []string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), argv, env{Stdout: &stdout, Stderr: &stderr, Now: func() time.Time { return now },
		Getenv: func(k string) string {
			if k == "OPSBOARD_TEMPO_TOKEN" {
				return token
			}
			return ""
		}})
	return result{code, stdout.String(), stderr.String()}
}

type evidenceJSON struct {
	Candidates []struct {
		Evidence struct {
			Status, Reason string
			Samples        []struct {
				Date       string
				Sequential []struct{ Calls int }
			}
		}
	}
}

func decodeEvidence(t *testing.T, s string) (out evidenceJSON, statuses string) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	var list []string
	for _, c := range out.Candidates {
		list = append(list, c.Evidence.Status)
	}
	return out, strings.Join(list, ",")
}

func server(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestCandidatesEvidence(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400}, load{"b", "/y", workdays, 400})
	var queries []url.Values
	tempo := server(t, func(w http.ResponseWriter, r *http.Request) {
		name := "tempo-trace.json"
		if r.URL.Path == "/api/search" {
			name = "tempo-search.json"
			queries = append(queries, r.URL.Query())
		}
		b, err := os.ReadFile("../../evidence/testdata/" + name)
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(b)
	})
	rule, err := os.ReadFile(ruleFile)
	if err != nil {
		t.Fatal(err)
	}
	one := file(t, "one.yaml", strings.Replace(string(rule), "max_candidates: 20", "max_candidates: 1", 1))
	got := evidenceRun(t, "", args(db, "latest", "--rules", one, "--tempo", tempo))
	if got.code != exitOK || got.stderr != "" {
		t.Fatalf("%+v", got)
	}
	out, statuses := decodeEvidence(t, got.stdout)
	if statuses != "ok,skipped" {
		t.Fatalf("statuses = %s: %s", statuses, got.stdout)
	}
	sample := out.Candidates[0].Evidence.Samples[0]
	if sample.Date != "2026-12-21" || len(sample.Sequential) != 1 || sample.Sequential[0].Calls != 6 {
		t.Errorf("sample = %+v", sample)
	}
	// 최근 느린 날의 업무 시간대(09~18 KST)를 levels_ms[0] 이상으로 찾는다.
	q := queries[0]
	if len(queries) != 1 || q.Get("start") != "1797811200" || q.Get("end") != "1797843600" ||
		!strings.HasSuffix(q.Get("q"), "duration >= 300ms }") || !strings.Contains(q.Get("q"), `service.name = "a"`) {
		t.Errorf("queries = %v", queries)
	}
}

func TestCandidatesEvidenceNotRequested(t *testing.T) {
	got := runAt(t, now, args(database(t, load{"a", "/x", workdays, 400}), "latest")...)
	if _, statuses := decodeEvidence(t, got.stdout); got.code != exitOK || statuses != "not_requested" {
		t.Fatalf("%+v", got)
	}
}

func TestCandidatesEvidenceUnavailable(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	tempo := server(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "secret-body", http.StatusInternalServerError)
	})
	got := evidenceRun(t, "secret-token", args(db, "latest", "--tempo", tempo))
	out, statuses := decodeEvidence(t, got.stdout)
	if got.code != exitOK || statuses != "unavailable" || out.Candidates[0].Evidence.Reason != "http_500" {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.stderr, "endpoint:a/GET /x") || !strings.Contains(got.stderr, "http_500") ||
		strings.Contains(got.stdout+got.stderr, "secret") {
		t.Errorf("stderr = %s", got.stderr)
	}
}

func TestCandidatesEvidenceExitCodes(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	got := evidenceRun(t, "secret-token", args(db, "latest", "--tempo", "http://tempo.example:3200"))
	if got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, "https") || strings.Contains(got.stderr, "secret") {
		t.Errorf("%+v", got)
	}
	// 인자 오류는 실행 전이라 상태 저장소를 만들지 않는다.
	if _, err := os.Stat(stateDB(db)); !os.IsNotExist(err) {
		t.Errorf("상태 저장소를 만듦: %v", err)
	}
}

// hangingTempo는 요청에 답하지 않는 Tempo다. 받은 요청 수를 센다.
func hangingTempo(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	release := make(chan struct{})
	var requests atomic.Int64
	url := server(t, func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		<-release
	})
	t.Cleanup(func() { close(release) }) // 서버를 닫기 전에 handler를 끝낸다
	return url, &requests
}

func twentyLoads() []load {
	var out []load
	for i := range 20 {
		out = append(out, load{"a", fmt.Sprintf("/r%02d", i), workdays, 400})
	}
	return out
}

func slowCandidates(n int) []outputEndpoint {
	out := make([]outputEndpoint, n)
	for i := range out {
		out[i] = outputEndpoint{ID: fmt.Sprintf("endpoint:a/GET /r%02d", i), Service: "a", Method: "GET",
			Route: fmt.Sprintf("/r%02d", i), Days: []rules.Day{{Date: "2026-12-21", State: rules.DaySlow, P50MS: 400}}}
	}
	return out
}

// attach는 요청 하나의 제한 시간을 100ms로 줄인 Tempo로 근거를 붙이고 후보별 결과를 적는다.
func attach(t *testing.T, url string, n int) (statuses []string, stderr string) {
	t.Helper()
	rule, err := loadRule(ruleFile)
	if err != nil {
		t.Fatal(err)
	}
	src, err := evidence.NewTempo(url, "", &http.Client{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	list := slowCandidates(n)
	var warnings bytes.Buffer
	if err := attachEvidence(t.Context(), src, rule, list, &warnings); err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		statuses = append(statuses, strings.TrimSuffix(string(c.Evidence.Status)+":"+c.Evidence.Reason, ":"))
	}
	return statuses, warnings.String()
}

func TestAttachEvidenceStopsAfterConsecutiveFailures(t *testing.T) {
	url, requests := hangingTempo(t)
	got, stderr := attach(t, url, 20)
	want := slices.Concat(slices.Repeat([]string{"unavailable:timeout"}, 3), slices.Repeat([]string{"unavailable:aborted"}, 17))
	if !slices.Equal(got, want) || requests.Load() != 3 {
		t.Fatalf("요청 %d번: %v", requests.Load(), got)
	}
	if strings.Count(stderr, "경고:") != 20 {
		t.Errorf("stderr = %s", stderr)
	}
}

// 성공한 조회가 끼면 연속 실패를 처음부터 센다.
func TestAttachEvidenceCountsOnlyConsecutiveFailures(t *testing.T) {
	var requests atomic.Int64
	url := server(t, func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 3 {
			_, _ = w.Write([]byte(`{"traces":[]}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	got, _ := attach(t, url, 8)
	failed := "unavailable:http_503"
	want := []string{failed, failed, "no_sample", failed, failed, failed, "unavailable:aborted", "unavailable:aborted"}
	if !slices.Equal(got, want) || requests.Load() != 6 {
		t.Fatalf("요청 %d번: %v", requests.Load(), got)
	}
}

// 상태를 저장한 뒤 --timeout에 닿아도 저장한 후보를 결과로 낸다.
func TestCandidatesEvidenceTimeoutKeepsStateAndResult(t *testing.T) {
	db := database(t, twentyLoads()...)
	tempo, requests := hangingTempo(t)
	got := evidenceRun(t, "", args(db, "latest", "--tempo", tempo, "--timeout", "5s"))
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	out, _ := decodeEvidence(t, got.stdout)
	if len(out.Candidates) != 20 || requests.Load() != 1 {
		t.Fatalf("후보 %d개, 요청 %d번", len(out.Candidates), requests.Load())
	}
	for _, c := range out.Candidates {
		if c.Evidence.Status != "unavailable" || c.Evidence.Reason != "timeout" {
			t.Fatalf("evidence = %+v", c.Evidence)
		}
	}

	var want, stored []string
	for _, c := range decode(t, got.stdout).Candidates {
		want = append(want, c.Fingerprint+" "+c.State)
	}
	list := runAt(t, now, "state", "list", "--state-db", stateDB(db))
	var saved stateOutput
	if err := json.Unmarshal([]byte(list.stdout), &saved); err != nil {
		t.Fatalf("%v: %+v", err, list)
	}
	for _, c := range saved.Candidates {
		stored = append(stored, c.Fingerprint+" "+string(c.State))
	}
	slices.Sort(want)
	slices.Sort(stored)
	if !slices.Equal(want, stored) {
		t.Errorf("결과 %v, 저장 %v", want, stored)
	}
}
