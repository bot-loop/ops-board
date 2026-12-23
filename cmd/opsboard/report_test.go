package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
	"github.com/bot-loop/ops-board/weekly"
)

const reportRuleFile = "../../rules/report.yaml"

type reportDir struct{ dir string }

func (d reportDir) path(name string) string { return filepath.Join(d.dir, name) }

func (d reportDir) args(week string, more ...string) []string {
	return append([]string{"report", "--week", week, "--db", d.path("sketch.db"), "--state-db", d.path("state.db"),
		"--alerts-db", d.path("alerts.db"), "--issues", d.path("issues.json"), "--rules", reportRuleFile,
		"--slow-rules", ruleFile, "--scores-out", d.path("scores.jsonl"), "--bot-version", "test", "--trigger", "human",
		"--data-scope", "internal", "--spans-out", d.path("spans.jsonl")}, more...)
}

// traffic는 현지 date 10시 창에 끝난 GET /orders 요청 n건을 저장소에 넣는다. at은 넣는 시각이다.
func (d reportDir) traffic(t *testing.T, date time.Time, n, ms int, at time.Time) {
	t.Helper()
	s, err := sketch.Open(t.Context(), d.path("sketch.db"), sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(date.Year(), date.Month(), date.Day(), 10, 1, 0, 0, kst)
	var spans []string
	for i := range n {
		spans = append(spans, fmt.Sprintf(`{"traceId":"t","spanId":"%d-%d","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
			`"attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/orders"}}]}`,
			end.Unix(), i, end.Add(-time.Duration(ms)*time.Millisecond).UnixNano(), end.UnixNano()))
	}
	doc := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},"scopeSpans":[{"spans":[` +
		strings.Join(spans, ",") + `]}]}]}` + "\n"
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(doc), at); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// issues는 후보 fp의 이슈 하나가 든 목록을 쓴다. closed가 zero면 열린 이슈다.
func (d reportDir) issues(t *testing.T, asOf time.Time, fp string, created, closed time.Time) {
	t.Helper()
	issue := map[string]any{"ref": "o/r#1", "dedupe_key": fp, "created_at": created}
	if !closed.IsZero() {
		issue["closed_at"] = closed
	}
	b, err := json.Marshal(map[string]any{"schema": "ops-board.issues.v1", "as_of": asOf, "issues": []any{issue}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.path("issues.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fixture는 12-01에 처음 나온 후보 하나, 투표가 있는 알림 하나, 그 후보의 요청 400건(900ms)을 만든다.
func reportFixture(t *testing.T) (reportDir, string) {
	t.Helper()
	d := reportDir{t.TempDir()}
	d.traffic(t, time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), 400, 900, now)

	state, err := candidate.Open(t.Context(), d.path("state.db"))
	if err != nil {
		t.Fatal(err)
	}
	found, err := state.Apply(t.Context(), candidate.Evaluation{RuleID: "slow-p50", RuleVersion: "v", Report: rules.Report{
		Date: "2026-12-01", Collected: true, Endpoints: []rules.Endpoint{{
			Key: sketch.Key{Service: "shop", Method: "GET", Route: "/orders"}, Verdict: rules.Satisfied, LevelMS: 500, SlowDays: 7,
		}}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}

	alerts, err := alert.Open(t.Context(), d.path("alerts.db"))
	if err != nil {
		t.Fatal(err)
	}
	sent := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	if err := alerts.Observe(t.Context(), []alert.Signal{{RuleID: "slo-burn", RuleVersion: "v", Subject: "s",
		State: alert.Firing, Severity: alert.Page, Code: "c"}}, sent); err != nil {
		t.Fatal(err)
	}
	due, err := alerts.Due(t.Context(), "slo-burn")
	if err != nil {
		t.Fatal(err)
	}
	if err := alerts.MarkNotified(t.Context(), []string{due[0].ID}, sent); err != nil {
		t.Fatal(err)
	}
	if _, err := alerts.Vote(t.Context(), alert.Vote{Fingerprint: due[0].Fingerprint, Number: 1, Person: "person:alice",
		Value: alert.VoteNeeded}, sent); err != nil {
		t.Fatal(err)
	}
	if err := alerts.Close(); err != nil {
		t.Fatal(err)
	}
	d.issues(t, now, found[0].Fingerprint, time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC), time.Time{})
	return d, found[0].Fingerprint
}

func reportRun(t *testing.T, at time.Time, args []string) (weekly.Output, result) {
	t.Helper()
	got := runAt(t, at, args...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	var out weekly.Output
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("%v: %s", err, got.stdout)
	}
	return out, got
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReportWritesResult(t *testing.T) {
	d, _ := reportFixture(t)
	out, got := reportRun(t, now, d.args("2026-W51"))
	if out.Week != "2026-W51" || out.Conversion.Converted != 1 || out.Alerts.Page != 1 || *out.Alerts.VotedRatio != 1 ||
		out.Collect.EmptyBusinessHours != 45 {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(got.stderr, "45개") {
		t.Errorf("경고 없음: %q", got.stderr)
	}
	span := readText(t, d.path("spans.jsonl"))
	for _, want := range []string{`"bot.ops_board.command":"report"`, `"bot.ops_board.converted":1`, `"bot.ops_board.notices":1`,
		`"bot.ops_board.scores":1`, `"report:2026-W51"`} {
		if !strings.Contains(span, want) {
			t.Errorf("%s 없음: %s", want, span)
		}
	}
}

func TestReportOmitsPeople(t *testing.T) {
	d, _ := reportFixture(t)
	_, got := reportRun(t, now, d.args("2026-W51"))
	for name, text := range map[string]string{"stdout": got.stdout, "scores": readText(t, d.path("scores.jsonl")),
		"spans": readText(t, d.path("spans.jsonl"))} {
		if strings.Contains(text, "person:") || strings.Contains(text, "alice") || strings.Contains(text, `"by"`) {
			t.Errorf("%s에 사람 id: %s", name, text)
		}
	}
}

func TestReportTwiceSameScores(t *testing.T) {
	d, _ := reportFixture(t)
	_, first := reportRun(t, now, d.args("2026-W51"))
	scores := readText(t, d.path("scores.jsonl"))
	_, second := reportRun(t, now.Add(time.Hour), d.args("2026-W51"))
	if first.stdout != second.stdout || readText(t, d.path("scores.jsonl")) != scores+scores {
		t.Fatalf("%s\n%s\n%s", first.stdout, second.stdout, readText(t, d.path("scores.jsonl")))
	}
}

func TestP50DeltaAfterRetention(t *testing.T) {
	d, fp := reportFixture(t)
	created := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	// 이슈를 처음 본 보고가 기준값을 저장한다.
	reportRun(t, now, d.args("2026-W51"))

	// 60일 뒤에 닫힌다. 앞 구간의 집계는 지워졌다.
	closed := created.AddDate(0, 0, 60)
	later := time.Date(2027, 2, 16, 0, 30, 0, 0, time.UTC)
	store, err := sketch.Open(t.Context(), d.path("sketch.db"), sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.Prune(t.Context(), later); err != nil || n == 0 {
		t.Fatal(n, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	d.traffic(t, time.Date(2027, 2, 2, 0, 0, 0, 0, time.UTC), 400, 200, later)
	d.issues(t, later, fp, created, closed)

	out, _ := reportRun(t, later, d.args("2027-W06"))
	if len(out.Improvements) != 1 || out.Improvements[0].DeltaMS > -650 || out.Improvements[0].DeltaMS < -750 {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(readText(t, d.path("scores.jsonl")), `"name":"p50_delta_ms"`) {
		t.Error("p50_delta_ms Score 없음")
	}
}

// 빈 저장소로 한 번 돌린 뒤 정상 저장소로 다시 돌리면, 요청 0건 기준값이 남지 않아 개선량이 나온다.
func TestReportRecoversAfterEmptyDB(t *testing.T) {
	d, fp := reportFixture(t)
	d.traffic(t, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), 400, 200, now)
	d.issues(t, now, fp, time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC), time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC))
	empty, err := sketch.Open(t.Context(), d.path("empty.db"), sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := empty.Close(); err != nil {
		t.Fatal(err)
	}
	args := d.args("2026-W51")
	for i, a := range args {
		if a == "--db" {
			args[i+1] = d.path("empty.db")
		}
	}
	baselines := func() []candidate.Baseline {
		t.Helper()
		state, err := candidate.Open(t.Context(), d.path("state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = state.Close() }()
		got, err := state.Baselines(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	out, _ := reportRun(t, now, args)
	if len(out.Improvements) != 0 || len(out.Pending) != 1 || out.Pending[0].Reason != weekly.FewRequests {
		t.Fatalf("%+v", out)
	}
	if got := baselines(); len(got) != 0 {
		t.Fatalf("요청 0건 기준값을 저장함: %+v", got)
	}

	out, _ = reportRun(t, now, d.args("2026-W51"))
	if len(out.Improvements) != 1 || len(out.Pending) != 0 || out.Improvements[0].DeltaMS > -650 || out.Improvements[0].DeltaMS < -750 {
		t.Fatalf("%+v", out)
	}
	if got := baselines(); len(got) != 1 || got[0].Requests != 400 {
		t.Fatalf("%+v", got)
	}
}

// UTC 정시가 아닌 시간대는 두 규칙 파일 모두에서 인자 오류다.
func TestReportRejectsHalfHourZone(t *testing.T) {
	d, _ := reportFixture(t)
	for flag, path := range map[string]string{"--rules": reportRuleFile, "--slow-rules": ruleFile} {
		t.Run(flag, func(t *testing.T) {
			text := readText(t, path)
			if !strings.Contains(text, "Asia/Seoul") {
				t.Fatal("규칙 파일의 시간대가 바뀜")
			}
			kolkata := d.path("kolkata.yaml")
			if err := os.WriteFile(kolkata, []byte(strings.ReplaceAll(text, "Asia/Seoul", "Asia/Kolkata")), 0o600); err != nil {
				t.Fatal(err)
			}
			args := d.args("2026-W51")
			for i, a := range args {
				if a == flag {
					args[i+1] = kolkata
				}
			}
			if got := runAt(t, now, args...); got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, "Asia/Kolkata") {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestReportFailures(t *testing.T) {
	d, fp := reportFixture(t)
	replaced := func(flag, value string) []string {
		out := d.args("2026-W51")
		for i, a := range out {
			if a == flag {
				out[i+1] = value
			}
		}
		return out
	}
	badRule := d.path("bad.yaml")
	if err := os.WriteFile(badRule, []byte("schema: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		args []string
		code int
	}{
		"no_week":       {replaced("--week", ""), exitUsage},
		"no_issues":     {replaced("--issues", ""), exitUsage},
		"positional":    {d.args("2026-W51", "x"), exitUsage},
		"open_week":     {d.args("2026-W52"), exitUsage},
		"bad_week":      {d.args("2026-51"), exitUsage},
		"bad_rules":     {replaced("--rules", badRule), exitUsage},
		"bad_slow":      {replaced("--slow-rules", badRule), exitUsage},
		"missing_db":    {replaced("--db", d.path("none.db")), exitFail},
		"missing_state": {replaced("--state-db", d.path("none-state.db")), exitFail},
		"missing_alert": {replaced("--alerts-db", d.path("none-alerts.db")), exitFail},
		"missing_list":  {replaced("--issues", d.path("none.json")), exitFail},
		"scores_dir":    {replaced("--scores-out", filepath.Join(badRule, "x")), exitRecord},
	} {
		t.Run(name, func(t *testing.T) {
			if got := runAt(t, now, c.args...); got.code != c.code {
				t.Fatalf("%+v", got)
			}
		})
	}
	for _, name := range []string{"none.db", "none-state.db", "none-alerts.db"} {
		if _, err := os.Stat(d.path(name)); !os.IsNotExist(err) {
			t.Errorf("%s를 만듦: %v", name, err)
		}
	}
	// 보고 주가 끝나기 전에 만든 목록
	d.issues(t, time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC), fp, now, time.Time{})
	if got := runAt(t, now, d.args("2026-W51")...); got.code != exitFail || got.stdout != "" || !strings.Contains(got.stderr, "as_of") {
		t.Fatalf("%+v", got)
	}
}
