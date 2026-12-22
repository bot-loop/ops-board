package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func args(db, date string, more ...string) []string {
	return append([]string{"candidates", "--db", db, "--rules", ruleFile, "--date", date, "--state-db", stateDB(db)}, more...)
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
	got := runAt(t, now, "candidates", "--db", fast, "--rules", ruleFile, "--date", "2026-12-21", "--state-db", stateDB(db))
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
		"bad_rule":      {[]string{"candidates", "--db", db, "--rules", badRule, "--date", "latest", "--state-db", stateDB(db)}, exitUsage, "schema"},
		"missing_rule":  {[]string{"candidates", "--db", db, "--rules", missing, "--date", "latest", "--state-db", stateDB(db)}, exitUsage, "규칙 파일"},
		"weekend":       {args(db, "2026-12-20"), exitUsage, "업무일"},
		"open_day":      {args(db, "2026-12-22"), exitUsage, "닫히지"},
		"bad_date":      {args(db, "yesterday"), exitUsage, "날짜"},
		"timeout":       {args(db, "latest", "--timeout", "1ns"), exitFail, "deadline"},
		"out_is_dir":    {args(db, "latest", "--out", outDir), exitFail, "이름 바꾸기"},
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
