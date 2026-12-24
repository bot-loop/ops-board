package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/logs"
)

const (
	logRuleFile = "../../rules/logs.yaml"
	weekFile    = "../../logs/testdata/week.jsonl"
	planted     = "24b0cbb87a37dc80df60c78f0b6fcc4d2795dc9bf405a055f960389e2bb227af"
)

// W51이 닫힌 뒤다.
var afterWeek = time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)

type logsDir struct{ dir string }

func (l logsDir) logs() string   { return filepath.Join(l.dir, "logs") }
func (l logsDir) state() string  { return filepath.Join(l.dir, "candidates.db") }
func (l logsDir) alerts() string { return filepath.Join(l.dir, "alerts.db") }
func (l logsDir) spans() string  { return filepath.Join(l.dir, "spans.jsonl") }

func (l logsDir) args(more ...string) []string {
	return append([]string{"log-errors", "--week", "2026-W51", "--logs", l.logs(), "--rules", logRuleFile,
		"--state-db", l.state(), "--alerts-db", l.alerts(), "--bot-version", "test", "--trigger", "human",
		"--data-scope", "internal", "--spans-out", l.spans()}, more...)
}

func (l logsDir) put(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(l.logs(), name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// logFixture는 content가 든 로그 디렉터리와 빈 알림 저장소를 만든다.
func logFixture(t *testing.T, content string) logsDir {
	t.Helper()
	l := logsDir{t.TempDir()}
	if err := os.Mkdir(l.logs(), 0o700); err != nil {
		t.Fatal(err)
	}
	l.put(t, "logs.jsonl", content)
	store, err := alert.Open(t.Context(), l.alerts())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return l
}

func weekLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(weekFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// manyErrors는 이틀에 걸쳐 5번씩 난 템플릿 n개다.
func manyErrors(n int) string {
	var b strings.Builder
	for i := range n {
		for j := range 5 {
			at := time.Date(2026, 12, 15+j%2, 3, 0, 0, 0, time.UTC)
			fmt.Fprintf(&b, `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"demo-shop"}}]},`+
				`"scopeLogs":[{"logRecords":[{"timeUnixNano":"%d","severityNumber":17,"body":{"stringValue":"failure kind %c"}}]}]}]}`+"\n",
				at.UnixNano(), 'a'+i)
		}
	}
	return b.String()
}

func logRun(t *testing.T, want int, args []string) logErrorsOutput {
	t.Helper()
	got := runAt(t, afterWeek, args...)
	if got.code != want {
		t.Fatalf("%+v", got)
	}
	var out logErrorsOutput
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("%v: %s", err, got.stdout)
	}
	return out
}

func TestLogErrorsFindsPlantedError(t *testing.T) {
	l := logFixture(t, weekLog(t))
	// 쓰는 중인 마지막 줄은 읽지 않는다.
	l.put(t, "partial.jsonl", `{"resourceLogs":[`)
	out := logRun(t, exitOK, l.args())
	if out.Schema != logErrorsSchema || out.Week != "2026-W51" || out.Rule.ID != "silent-error" || len(out.Candidates) != 1 ||
		out.Records != 22 || out.Unparsed != 0 || out.Known != 0 || out.OverLimit != 0 || out.Alerted != 0 {
		t.Fatalf("%+v", out)
	}
	c := out.Candidates[0]
	if c.Fingerprint != planted || c.Template != "retry gave up after * attempts" || c.Service != "demo-shop" ||
		c.Scope != "worker" || c.Count != 5 || c.Days != 2 || c.FirstAt != "2026-12-14T01:01:00Z" ||
		c.LastAt != "2026-12-15T02:01:00Z" || c.Code.Status != "not_checked" || c.Code.Repo != "bot-loop/ops-board" {
		t.Fatalf("%+v", c)
	}
	wantAttrs(t, oneSpan(t, l.spans()), map[string]any{
		"bot.execution_status": "success", "bot.ops_board.command": "log-errors", "bot.ops_board.records": int64(22),
		"bot.ops_board.errors": int64(11), "bot.ops_board.templates": int64(2), "bot.ops_board.new": int64(1),
		"bot.ops_board.fingerprints": planted,
	})
	span, err := os.ReadFile(l.spans())
	if err != nil || strings.Contains(string(span), "retry") || strings.Contains(string(span), "demo-shop") {
		t.Fatalf("span에 로그 문장이나 서비스가 있음: %s %v", span, err)
	}
}

func TestLogErrorsTwiceCreatesNothing(t *testing.T) {
	l := logFixture(t, weekLog(t))
	logRun(t, exitOK, l.args())
	out := logRun(t, exitOK, l.args())
	if len(out.Candidates) != 0 || out.Known != 1 {
		t.Fatalf("%+v", out)
	}
	if list := stateRun(t, "list", "--state-db", l.state()); len(list.Candidates) != 1 {
		t.Fatalf("%+v", list)
	}
}

func TestLogErrorsStopsAtFive(t *testing.T) {
	out := logRun(t, exitOK, logFixture(t, manyErrors(6)).args())
	if len(out.Candidates) != 5 || out.OverLimit != 1 {
		t.Fatalf("%+v", out)
	}
}

func TestLogErrorsRerunKeepsWeeklyLimit(t *testing.T) {
	l := logFixture(t, manyErrors(6))
	logRun(t, exitOK, l.args())
	out := logRun(t, exitOK, l.args())
	if len(out.Candidates) != 0 || out.OverLimit != 1 || out.Known != 5 {
		t.Fatalf("%+v", out)
	}
}

func TestLogErrorsDropsAlerted(t *testing.T) {
	l := logFixture(t, weekLog(t))
	store, err := alert.Open(t.Context(), l.alerts())
	if err != nil {
		t.Fatal(err)
	}
	err = store.Observe(t.Context(), []alert.Signal{{RuleID: "slo-burn", Subject: "s", Service: "demo-shop",
		State: alert.Firing, Severity: alert.Page}}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if out := logRun(t, exitOK, l.args()); len(out.Candidates) != 0 || out.Alerted != 1 {
		t.Fatalf("%+v", out)
	}
}

func TestLogErrorsLocatesCodeAndRoute(t *testing.T) {
	route := `"attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},` +
		`{"key":"http.route","value":{"stringValue":"/orders/{id}"}}],"body"`
	raw := strings.ReplaceAll(route, "/orders/{id}", "/orders/12345")
	unknown := strings.Replace(route, `"GET"`, `"retry-12345"`, 1)
	for name, c := range map[string]struct{ attrs, route string }{
		"template": {route, "/orders/{id}"}, "raw": {raw, ""}, "unknown_method": {unknown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			l := logFixture(t, strings.ReplaceAll(weekLog(t), `"body"`, c.attrs))
			src := t.TempDir()
			if err := os.WriteFile(filepath.Join(src, "w.go"), []byte("// x\nlog(\"retry gave up after %d\")\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out := logRun(t, exitOK, l.args("--checkout", "demo-shop="+src))
			code := out.Candidates[0].Code
			if code.Status != "found" || code.Path != "w.go" || code.Line != 2 || code.Repo != "bot-loop/ops-board" {
				t.Fatalf("%+v", code)
			}
			got := runAt(t, afterWeek, "state", "list", "--state-db", l.state())
			want := `"code":{"status":"found","repo":"bot-loop/ops-board","path":"w.go","line":2}`
			if got.code != exitOK || !strings.Contains(got.stdout, want) || strings.Contains(got.stdout, src) {
				t.Fatalf("%+v", got)
			}
			store := openCandidates(t, l.state())
			if len(store) != 1 || store[0].Route != c.route || (store[0].Method == "") != (c.route == "") {
				t.Fatalf("%+v", store)
			}
		})
	}
}

func TestLogErrorsNoLogsExits3(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "other_week": manyErrors(1)} {
		t.Run(name, func(t *testing.T) {
			l := logFixture(t, content)
			args := l.args()
			if name == "other_week" {
				args = l.args("--week", "2026-W50")
			}
			out := logRun(t, exitUndecidable, args)
			if out.Records != 0 || len(out.Candidates) != 0 {
				t.Fatalf("%+v", out)
			}
			if _, err := os.Stat(l.state()); !os.IsNotExist(err) {
				t.Errorf("상태 저장소를 만듦: %v", err)
			}
			wantAttrs(t, oneSpan(t, l.spans()), map[string]any{"bot.execution_status": "undecidable"})
		})
	}
}

func TestLogErrorsExitCodes(t *testing.T) {
	good := weekLog(t)
	for name, c := range map[string]struct {
		content string
		more    []string
		code    int
		msg     string
	}{
		"customer":        {good, []string{"--data-scope", "customer"}, exitUsage, "고객"},
		"open_week":       {good, []string{"--week", "2026-W52"}, exitUsage, "닫히지"},
		"bad_week":        {good, []string{"--week", "51"}, exitUsage, "ISO"},
		"no_logs_dir":     {good, []string{"--logs", "nowhere"}, exitUsage, "--logs"},
		"unknown_service": {good, []string{"--checkout", "x=."}, exitUsage, "--checkout"},
		"bad_checkout":    {good, []string{"--checkout", "demo-shop=nowhere"}, exitUsage, "checkout"},
		"positional":      {good, []string{"extra"}, exitUsage, "log-errors"},
		"broken_line":     {good + "{x\n", nil, exitFail, "logs.jsonl"},
		"spans_line":      {`{"resourceSpans":[]}` + "\n", nil, exitFail, "logs.jsonl"},
		"no_alerts_db":    {good, []string{"--alerts-db", "nowhere.db"}, exitFail, "nowhere.db"},
	} {
		t.Run(name, func(t *testing.T) {
			l := logFixture(t, c.content)
			got := runAt(t, afterWeek, l.args(c.more...)...)
			if got.code != c.code || got.stdout != "" || !strings.Contains(got.stderr, c.msg) {
				t.Fatalf("%+v", got)
			}
			if _, err := os.Stat(l.state()); !os.IsNotExist(err) {
				t.Errorf("상태 저장소를 만듦: %v", err)
			}
		})
	}
}

func TestLogErrorsOlderWeekExits2(t *testing.T) {
	l := logFixture(t, weekLog(t))
	logRun(t, exitOK, l.args())
	// W50에는 고정 로그의 12월 13일 줄이 있다.
	got := runAt(t, afterWeek, l.args("--week", "2026-W50")...)
	if got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, "이른 날짜") {
		t.Fatalf("%+v", got)
	}
	all := spans(t, l.spans())
	if len(all) != 2 {
		t.Fatalf("span %d개", len(all))
	}
	wantAttrs(t, all[1], map[string]any{"bot.execution_status": "failure", "bot.task_key": "log-errors:2026-W50",
		"bot.output_ref": nil})
}

func TestScanLogsRestartsOnRotation(t *testing.T) {
	l := logFixture(t, manyErrors(1))
	cfg := logs.Config{From: afterWeek.AddDate(0, 0, -14), To: afterWeek, Location: time.UTC, MaxTemplates: 10, MaxLineBytes: 1 << 20}
	rotated := false
	scan, err := scanLogs(t.Context(), l.logs(), cfg, func(path string) (*os.File, error) {
		if !rotated {
			rotated = true
			return nil, fs.ErrNotExist
		}
		return os.Open(path)
	})
	if err != nil || scan.Records != 5 {
		t.Fatal(scan, err)
	}
	_, err = scanLogs(t.Context(), l.logs(), cfg, func(string) (*os.File, error) { return nil, fs.ErrNotExist })
	if !errors.Is(err, errRotated) {
		t.Fatal(err)
	}
}
