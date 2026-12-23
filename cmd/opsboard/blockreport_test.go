package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
)

const blockReportRuleFile = "../../rules/block-report.yaml"

// 2026-W53(서울)은 2026-12-27T15:00:00Z부터 2027-01-03T15:00:00Z까지다.
var (
	blockReportNow       = time.Date(2027, 1, 4, 0, 30, 0, 0, time.UTC)
	blockReportWeekStart = time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
)

type blockReportDir struct{ dir string }

func (d blockReportDir) alerts() string  { return filepath.Join(d.dir, "alerts.db") }
func (d blockReportDir) records() string { return filepath.Join(d.dir, "records.json") }
func (d blockReportDir) spans() string   { return filepath.Join(d.dir, "spans.jsonl") }

// newBlockReportDir은 at의 시각마다 제안 하나를 가진 알림 저장소를 만든다. i번째 제안의 ID는 문자 i를 64번 쓴 것이다.
func newBlockReportDir(t *testing.T, at ...time.Time) blockReportDir {
	t.Helper()
	d := blockReportDir{t.TempDir()}
	store, err := alert.Open(t.Context(), d.alerts())
	if err != nil {
		t.Fatal(err)
	}
	for i, when := range at {
		if err := store.MarkBlockProposed(t.Context(), alert.BlockProposal{Gateway: "local-envoy", CIDR: "203.0.113.7/32",
			Seq: i + 1, ID: blockReportID(i), Fingerprint: "f", Number: 1, TTL: time.Hour, At: when}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return d
}

func blockReportID(i int) string { return strings.Repeat(string(rune('a'+i)), 64) }

const emptyGateway = `{"name":"local-envoy","observed_at":"2027-01-04T00:20:00Z","rules":[]}`

func (d blockReportDir) write(t *testing.T, proposals, gateways string) {
	t.Helper()
	writeFile(t, d.records(), `{"schema":"ops-board.block_records.v1","as_of":"2027-01-04T00:30:00Z",`+
		`"proposals":[`+proposals+`],"gateways":[`+gateways+`]}`)
}

func (d blockReportDir) run(t *testing.T, more ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	args := append([]string{"block-report", "--week", "2026-W53", "--records", d.records(), "--alerts-db", d.alerts(),
		"--rules", blockReportRuleFile, "--spans-out", d.spans(), "--bot-version", "test", "--trigger", "schedule",
		"--data-scope", "internal"}, more...)
	code := run(t.Context(), args, env{Stdout: &stdout, Stderr: &stderr, Now: func() time.Time { return blockReportNow },
		Getenv: func(string) string { return "" }})
	return code, stdout.String(), stderr.String()
}

func (d blockReportDir) report(t *testing.T) (blockReportOutput, string) {
	t.Helper()
	code, stdout, stderr := d.run(t)
	if code != exitOK {
		t.Fatalf("code = %d, stderr = %s", code, stderr)
	}
	var out blockReportOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	return out, stderr
}

func TestBlockReportCommand(t *testing.T) {
	d := newBlockReportDir(t, blockReportWeekStart.Add(time.Hour))
	d.write(t, `{"id":"`+blockReportID(0)+`","submitted_at":"2026-12-28T01:01:00Z",`+
		`"approved_at":["2026-12-28T01:04:00Z","2026-12-28T01:09:00Z"],`+
		`"execution":{"started_at":"2026-12-28T01:09:05Z","result":"applied","readback_ok":true},"wrong_block_at":null}`,
		`{"name":"local-envoy","observed_at":"2027-01-04T00:20:00Z",`+
			`"rules":[{"cidr":"203.0.113.7/32","expires_at":"2026-12-28T02:09:05Z"}]}`)
	out, stderr := d.report(t)
	if out.Schema != blockReportSchema || out.Week != "2026-W53" || out.Rule.ID != "block-weekly" || out.Proposed != 1 ||
		len(out.MissingInRecords) != 0 || out.Approval.Approved != 1 || *out.Approval.P50Seconds != 480 ||
		out.Execution.Applied != 1 || len(out.Overdue) != 1 || *out.Overdue[0].OverdueSeconds != 598255 {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(stderr, "만료 지난 규칙 1") {
		t.Fatalf("stderr = %s", stderr)
	}
	s := oneSpan(t, d.spans())
	wantAttrs(t, s, map[string]any{"bot.task_key": "block-report:2026-W53", "bot.execution_status": "success",
		"bot.rule_id": "block-weekly", "bot.ops_board.command": "block-report", "bot.ops_board.proposed": int64(1),
		"bot.ops_board.approved": int64(1), "bot.ops_board.overdue": int64(1), "bot.ops_board.missing": int64(0)})
}

// block-report의 proposed는 저장소에서 읽은 그 주의 제안 수라 결과를 쓰지 못해도 그대로다.
func TestBlockReportWriteFailureKeepsProposed(t *testing.T) {
	d := newBlockReportDir(t, blockReportWeekStart.Add(time.Hour))
	d.write(t, "", emptyGateway)
	code, _, stderr := d.run(t, "--out", filepath.Join(d.dir, "no", "out.json"))
	if code != exitRecord {
		t.Fatalf("code = %d, stderr = %s", code, stderr)
	}
	wantAttrs(t, oneSpan(t, d.spans()), map[string]any{"bot.execution_status": "failure",
		"bot.ops_board.proposed": int64(1)})
}

func TestBlockReportMissingProposal(t *testing.T) {
	d := newBlockReportDir(t, blockReportWeekStart.Add(time.Hour))
	d.write(t, "", emptyGateway)
	out, stderr := d.report(t)
	if !slices.Equal(out.MissingInRecords, []string{blockReportID(0)}) || !strings.Contains(stderr, "기록에 없는 제안 1") {
		t.Fatalf("%+v, stderr = %s", out, stderr)
	}
}

// 서울 월요일 00:00 직전의 제안은 앞 주, 정각의 제안은 이 주다. UTC 월요일 00:00 직전이 아니다.
func TestBlockReportWeekBoundary(t *testing.T) {
	end := blockReportWeekStart.AddDate(0, 0, 7)
	d := newBlockReportDir(t, blockReportWeekStart.Add(-time.Second), blockReportWeekStart, end.Add(-time.Second), end)
	d.write(t, "", emptyGateway)
	out, _ := d.report(t)
	if out.Proposed != 2 || !slices.Equal(out.MissingInRecords, []string{blockReportID(1), blockReportID(2)}) {
		t.Fatalf("%+v", out)
	}
}

// 같은 기록은 줄의 순서가 달라도 같은 결과다.
func TestBlockReportTwiceSame(t *testing.T) {
	d := newBlockReportDir(t)
	proposal := func(i int, approved string) string {
		return `{"id":"` + blockReportID(i) + `","submitted_at":"2026-12-28T01:00:00Z","approved_at":["2026-12-28T01:01:00Z","` +
			approved + `"],"execution":null,"wrong_block_at":null}`
	}
	proposals := []string{proposal(0, "2026-12-28T01:02:00Z"), proposal(1, "2026-12-28T01:09:00Z"),
		proposal(2, "2026-12-28T01:05:00Z")}
	rules := []string{`{"cidr":"198.51.100.1/32","expires_at":null}`, `{"cidr":"192.0.2.1/32","expires_at":null}`}
	gateways := func() string {
		return `{"name":"local-envoy","observed_at":"2027-01-04T00:20:00Z","rules":[` + strings.Join(rules, ",") + `]},` +
			`{"name":"edge","observed_at":"2027-01-04T00:20:00Z","rules":[{"cidr":"198.51.100.9/32","expires_at":null}]}`
	}
	var results []string
	for range 3 {
		d.write(t, strings.Join(proposals, ","), gateways())
		code, stdout, stderr := d.run(t)
		if code != exitOK {
			t.Fatalf("code = %d, stderr = %s", code, stderr)
		}
		results = append(results, stdout)
		slices.Reverse(proposals)
		slices.Reverse(rules)
	}
	if results[0] != results[1] || results[0] != results[2] {
		t.Fatalf("%s\n%s", results[0], results[1])
	}
}

// 알림 저장소가 아닌 파일은 제안 0건의 보고가 되지 않고, 내용이 바뀌지 않는다.
func TestBlockReportForeignAlertsDB(t *testing.T) {
	for name, statements := range map[string][]string{
		"empty_file":       nil,
		"other_sqlite":     {"CREATE TABLE t (x)"},
		"other_version_1":  {"CREATE TABLE t (x)", "PRAGMA user_version = 1"},
		"same_version":     {"CREATE TABLE t (x)", "PRAGMA user_version = 3"},
		"versioned_no_sql": {"PRAGMA user_version = 1"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newBlockReportDir(t)
			d.write(t, "", emptyGateway)
			path := filepath.Join(t.TempDir(), "other.db")
			writeFile(t, path, "")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range statements {
				if _, err := db.ExecContext(t.Context(), s); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := d.run(t, "--alerts-db", path)
			if code != exitFail || stdout != "" {
				t.Fatalf("code = %d, stdout = %s, stderr = %s", code, stdout, stderr)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("파일이 바뀜: %d바이트 -> %d바이트", len(before), len(after))
			}
		})
	}
}

// 뒤의 빈 배열이 앞의 잘못된 항목을 가리지 않는다.
func TestBlockReportDuplicateKey(t *testing.T) {
	d := newBlockReportDir(t)
	d.write(t, `{"id":"x"}],"proposals":[`, emptyGateway)
	code, stdout, stderr := d.run(t)
	if code != exitFail || stdout != "" || !strings.Contains(stderr, "키 proposals가 중복") {
		t.Fatalf("code = %d, stdout = %s, stderr = %s", code, stdout, stderr)
	}
}

func TestBlockReportFailures(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(t *testing.T, d blockReportDir)
		args  []string
		noDB  bool // --alerts-db에 없는 파일을 준다
		code  int
		spans bool
	}{
		"open_week":   {args: []string{"--week", "2027-W01"}, code: exitUsage},
		"bad_week":    {args: []string{"--week", "2026-53"}, code: exitUsage},
		"no_rules":    {args: []string{"--rules", "none.yaml"}, code: exitUsage},
		"extra_arg":   {args: []string{"x"}, code: exitUsage},
		"no_records":  {args: []string{"--records", "none.json"}, code: exitFail, spans: true},
		"bad_records": {setup: func(t *testing.T, d blockReportDir) { writeFile(t, d.records(), "{}") }, code: exitFail, spans: true},
		"stale_gateway": {setup: func(t *testing.T, d blockReportDir) {
			d.write(t, "", `{"name":"local-envoy","observed_at":"2027-01-03T14:00:00Z","rules":[]}`)
		}, code: exitFail, spans: true},
		"no_alerts_db": {noDB: true, code: exitFail, spans: true},
		"span_failure": {args: []string{"--spans-out", "."}, code: exitRecord},
	} {
		t.Run(name, func(t *testing.T) {
			d := newBlockReportDir(t)
			d.write(t, "", emptyGateway)
			if c.setup != nil {
				c.setup(t, d)
			}
			// 없는 파일은 임시 폴더에 둔다. 확인이 빠져 파일이 생겨도 작업 트리에 남지 않는다.
			missing := filepath.Join(t.TempDir(), "none.db")
			args := c.args
			if c.noDB {
				args = []string{"--alerts-db", missing}
			}
			code, stdout, stderr := d.run(t, args...)
			if code != c.code || stdout != "" {
				t.Fatalf("code = %d, stdout = %s, stderr = %s", code, stdout, stderr)
			}
			if _, err := os.Stat(d.spans()); (err == nil) != c.spans {
				t.Fatalf("spans: %v", err)
			}
			if _, err := os.Stat(missing); err == nil {
				t.Fatal("없는 알림 저장소를 만듦")
			}
		})
	}
}
