package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

const muteRuleFile = "../../rules/mute.yaml"

func (a alertsFile) proposals() string { return filepath.Join(a.dir, "proposals") }
func (a alertsFile) spans() string     { return filepath.Join(a.dir, "spans.jsonl") }

func (a alertsFile) proposeArgs(more ...string) []string {
	out := []string{"propose", "mute", "--alerts-db", a.path, "--rules", muteRuleFile, "--out-dir", a.proposals(),
		"--spans-out", a.spans(), "--bot-version", "test", "--trigger", "schedule", "--data-scope", "internal"}
	return append(out, more...)
}

// noisy는 ticket으로 n번 발생하고 두 사람이 「안 봐도 됐음」을 누른 알림이다.
func (a alertsFile) noisy(t *testing.T, subject string, n int) string {
	t.Helper()
	fp := a.fire(t, subject, alert.Ticket, n)
	a.vote(t, now, fp, 1, "person:voter-one", "not_needed")
	a.vote(t, now, fp, 2, "person:voter-two", "not_needed")
	return fp
}

func (a alertsFile) documents(t *testing.T) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(a.proposals(), "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

type proposeJSON struct {
	Alerts      int
	Eligible    int
	CoolingDown int `json:"cooling_down"`
	OverLimit   int `json:"over_limit"`
	Rejected    int
	Proposal    *struct {
		ID     string
		Params struct {
			Alert    string
			Matchers []string
			Duration int64
			Reason   string
		}
	}
}

func decodePropose(t *testing.T, got result) proposeJSON {
	t.Helper()
	var out proposeJSON
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("%v: %+v", err, got)
	}
	return out
}

func TestProposeMuteSpanHasAction(t *testing.T) {
	a := newAlertsFile(t)
	fp := a.noisy(t, "demo-shop-latency", 4)
	got := runAt(t, now, a.proposeArgs()...)
	out := decodePropose(t, got)
	if got.code != exitOK || out.Alerts != 1 || out.Eligible != 1 || out.Proposal == nil {
		t.Fatalf("%+v", got)
	}
	p := out.Proposal.Params
	if p.Alert != "alert:"+fp || p.Duration != 259200 || !slices.Contains(p.Matchers, `severity="ticket"`) ||
		!strings.HasPrefix(p.Reason, "14일 동안 4회 발생, 안 봐도 됐음 2명, 봐야 했음 0명(mute-noisy@") {
		t.Errorf("%+v", p)
	}
	if docs := a.documents(t); len(docs) != 1 || filepath.Base(docs[0]) != out.Proposal.ID+".json" {
		t.Errorf("%v", docs)
	}
	s := oneSpan(t, a.spans())
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	version, _ := s["bot.rule_version"].(string)
	wantAttrs(t, s, map[string]any{"bot.execution_status": "success", "bot.task_key": "propose-mute:2026-12-22",
		"bot.proposed_action":    `{"action":"mute_alert","target":"alert:` + fp + `","reason":"mute-noisy@` + version + ` ` + fp + `"}`,
		"bot.ops_board.proposed": int64(1), "bot.ops_board.rejected": int64(0)})
}

func TestMuteReasonOmitsVoters(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	got := runAt(t, now, a.proposeArgs()...)
	docs := a.documents(t)
	if got.code != exitOK || len(docs) != 1 {
		t.Fatalf("%+v", got)
	}
	doc, err := os.ReadFile(docs[0])
	if err != nil {
		t.Fatal(err)
	}
	spans, err := os.ReadFile(a.spans())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{got.stdout, string(doc), string(spans)} {
		if strings.Contains(s, "voter-one") || strings.Contains(s, "voter-two") {
			t.Errorf("투표자가 들어감: %s", s)
		}
	}
}

func TestProposeMuteOnePerRun(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	more := a.noisy(t, "demo-shop-errors", 5)
	a.fire(t, "one-off", alert.Ticket, 1)
	out := decodePropose(t, runAt(t, now, a.proposeArgs()...))
	if out.Alerts != 3 || out.Eligible != 2 || out.OverLimit != 1 || out.Proposal == nil ||
		out.Proposal.Params.Alert != "alert:"+more || len(a.documents(t)) != 1 {
		t.Fatalf("%+v", out)
	}
	// 다음 실행에서 남은 것을 낸다.
	out = decodePropose(t, runAt(t, now.Add(time.Minute), a.proposeArgs()...))
	if out.CoolingDown != 1 || out.OverLimit != 0 || out.Proposal == nil || len(a.documents(t)) != 2 {
		t.Errorf("%+v", out)
	}
}

func TestProposeMuteCooldown(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	if out := decodePropose(t, runAt(t, now, a.proposeArgs()...)); out.Proposal == nil {
		t.Fatalf("%+v", out)
	}
	out := decodePropose(t, runAt(t, now.Add(6*24*time.Hour), a.proposeArgs()...))
	if out.CoolingDown != 1 || out.Proposal != nil || len(a.documents(t)) != 1 {
		t.Errorf("%+v", out)
	}
	out = decodePropose(t, runAt(t, now.Add(7*24*time.Hour), a.proposeArgs()...))
	if out.CoolingDown != 0 || out.Proposal == nil || len(a.documents(t)) != 2 {
		t.Errorf("%+v", out)
	}
}

// 결과를 쓰지 못하면 문서도 제안 기록도 남기지 않아 다음 실행에서 낸다.
func TestProposeMuteWriteFailure(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	if got := runAt(t, now, a.proposeArgs("--out", filepath.Join(a.dir, "no", "out.json"))...); got.code != exitRecord {
		t.Fatalf("%+v", got)
	}
	if len(a.documents(t)) != 0 {
		t.Error("문서를 냄")
	}
	wantAttrs(t, oneSpan(t, a.spans()), map[string]any{"bot.execution_status": "failure",
		"bot.ops_board.proposed": int64(0), "bot.ops_board.eligible": int64(1), "bot.proposed_action": nil})
	if out := decodePropose(t, runAt(t, now, a.proposeArgs()...)); out.Proposal == nil {
		t.Errorf("%+v", out)
	}
}

// 문서를 내지 못한 실행은 낸 제안이 없다. 결과는 나갔으므로 해시는 남는다.
func TestProposeMuteSubmitFailure(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	got := runAt(t, now, a.proposeArgs("--out-dir", filepath.Join(a.path, "x"))...)
	if got.code != exitRecord || decodePropose(t, got).Proposal == nil {
		t.Fatalf("%+v", got)
	}
	wantAttrs(t, oneSpan(t, a.spans()), map[string]any{"bot.execution_status": "failure", "bot.ops_board.proposed": int64(0),
		"bot.ops_board.eligible": int64(1), "bot.proposed_action": nil, "bot.output_ref": outputRef(got.stdout)})
	if out := decodePropose(t, runAt(t, now, a.proposeArgs()...)); out.Proposal == nil || out.CoolingDown != 0 {
		t.Errorf("%+v", out)
	}
}

// 거부한 알림을 건너뛰고 다음 것을 내지 않는다.
func TestProposeMuteRejected(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, strings.Repeat("s", 300), 5)
	a.noisy(t, "demo-shop-latency", 4)
	got := runAt(t, now, a.proposeArgs()...)
	out := decodePropose(t, got)
	if got.code != exitFail || out.Rejected != 1 || out.OverLimit != 1 || out.Proposal != nil || len(a.documents(t)) != 0 ||
		!strings.Contains(got.stderr, "256바이트") {
		t.Fatalf("%+v", got)
	}
	s := oneSpan(t, a.spans())
	wantAttrs(t, s, map[string]any{"bot.execution_status": "failure", "bot.ops_board.rejected": int64(1),
		"bot.ops_board.proposed": int64(0), "bot.proposed_action": nil})
}

func TestProposeMuteUsage(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	for name, args := range map[string][]string{
		"no_kind":    {"propose"},
		"other_kind": {"propose", "block"},
		"customer":   a.proposeArgs("--data-scope", "customer"),
		"no_out_dir": a.proposeArgs("--out-dir", ""),
		"bad_rule":   a.proposeArgs("--rules", burnRuleFile),
		"bad_trig":   a.proposeArgs("--trigger", "cron"),
		"positional": a.proposeArgs("extra"),
	} {
		if got := runAt(t, now, args...); got.code != exitUsage || got.stdout != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if len(a.documents(t)) != 0 || len(spans(t, a.spans())) != 0 {
		t.Error("실행함")
	}
	missing := filepath.Join(a.dir, "no.db")
	if got := runAt(t, now, a.proposeArgs("--alerts-db", missing)...); got.code != exitFail {
		t.Errorf("%+v", got)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("알림 저장소를 만듦: %v", err)
	}
}

const targetsFile = "../../rules/issue-targets.yaml"

// issueFixture는 느린 후보 하나와 로그 후보 둘이 든 상태 저장소다.
type issueFixture struct {
	dir, db                    string
	slow, logRoute, logNoRoute string
}

func newIssueFixture(t *testing.T) issueFixture {
	t.Helper()
	dir := t.TempDir()
	f := issueFixture{dir: dir, db: filepath.Join(dir, "candidates.db")}
	store, err := candidate.Open(t.Context(), f.db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	key := sketch.Key{Service: "demo-shop", Method: "GET", Route: "/orders/{id}"}
	records, err := store.Apply(t.Context(), candidate.Evaluation{RuleID: "slow-p50", RuleVersion: "v", Report: rules.Report{
		Date: "2026-12-21", Collected: true,
		Endpoints: []rules.Endpoint{{Key: key, Verdict: rules.Satisfied, LevelMS: 500, SlowDays: 9}},
	}}, now)
	if err != nil {
		t.Fatal(err)
	}
	f.slow = records[0].Fingerprint
	logged, err := store.ApplyLogErrors(t.Context(), "silent-error", "v", "2026-12-21", 5, []candidate.LogError{
		{Fingerprint: strings.Repeat("a", 64), Service: "demo-shop", Scope: "app", Template: "with route",
			Method: key.Method, Route: key.Route, Count: 2, Days: 1},
		{Fingerprint: strings.Repeat("b", 64), Service: "demo-shop", Scope: "app", Template: "no route", Count: 1, Days: 1},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range logged.New {
		if r.Route == "" {
			f.logNoRoute = r.Fingerprint
		} else {
			f.logRoute = r.Fingerprint
		}
	}
	if f.logRoute == "" || f.logNoRoute == "" {
		t.Fatalf("%+v", logged)
	}
	return f
}

func (f issueFixture) proposals() string { return filepath.Join(f.dir, "proposals") }
func (f issueFixture) spans() string     { return filepath.Join(f.dir, "spans.jsonl") }

func (f issueFixture) args(fingerprint string, more ...string) []string {
	out := []string{"propose", "issue", "--state-db", f.db, "--targets", targetsFile, "--fingerprint", fingerprint,
		"--by", "person:picker", "--out-dir", f.proposals(), "--spans-out", f.spans(), "--bot-version", "test",
		"--trigger", "human", "--data-scope", "internal"}
	return append(out, more...)
}

func (f issueFixture) files(t *testing.T) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(f.proposals(), "*"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (f issueFixture) records(t *testing.T) []candidate.Record {
	t.Helper()
	store, err := candidate.Open(t.Context(), f.db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	got, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

type issueJSON struct {
	Schema   string
	Proposal struct {
		ID         string
		OnBehalfOf string `json:"on_behalf_of"`
		Params     struct {
			Title    string
			Evidence string
		}
	}
}

func propose1(t *testing.T, at time.Time, args []string) (issueJSON, string) {
	t.Helper()
	got := runAt(t, at, args...)
	var out issueJSON
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("%v: %+v", err, got)
	}
	return out, got.stdout
}

func TestProposeIssueSubmitsAndRecords(t *testing.T) {
	f := newIssueFixture(t)
	out, _ := propose1(t, now, f.args(f.slow))
	if out.Schema != proposeIssueSchema || out.Proposal.OnBehalfOf != "person:picker" ||
		out.Proposal.Params.Evidence != "endpoint:demo-shop/GET /orders/{id}" {
		t.Errorf("%+v", out)
	}
	id := out.Proposal.ID
	want := []string{filepath.Join(f.proposals(), id+".body.md"), filepath.Join(f.proposals(), id+".json")}
	if got := f.files(t); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	s := oneSpan(t, f.spans())
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	version, _ := s["bot.rule_version"].(string)
	wantAttrs(t, s, map[string]any{"bot.execution_status": "success", "bot.task_key": "propose-issue:" + f.slow,
		"bot.rule_id": "issue-targets", "bot.on_behalf_of": "person:picker", "bot.ops_board.proposed": int64(1),
		"bot.proposed_action": `{"action":"create_issue","target":"bot-loop/ops-board","reason":"issue-targets@` + version + ` ` + f.slow + `"}`})
}

// 결과를 쓰지 못한 실행은 낸 제안이 없다.
func TestProposeIssueWriteFailure(t *testing.T) {
	f := newIssueFixture(t)
	got := runAt(t, now, f.args(f.slow, "--out", filepath.Join(f.dir, "no", "out.json"))...)
	if got.code != exitRecord || len(f.files(t)) != 0 {
		t.Fatalf("%+v %v", got, f.files(t))
	}
	wantAttrs(t, oneSpan(t, f.spans()), map[string]any{"bot.execution_status": "failure",
		"bot.ops_board.proposed": int64(0), "bot.proposed_action": nil})
}

func TestProposeIssueEvidenceFromCandidates(t *testing.T) {
	for name, c := range map[string]struct{ fingerprint, status, want string }{
		"ok":          {"", `{"status":"ok","samples":[{"trace_id":"abc","date":"2026-12-21","duration_ms":600}]}`, "- 표본 trace `abc`: `2026-12-21`, 600ms\n"},
		"unavailable": {"", `{"status":"unavailable","reason":"connect"}`, "- 표본 trace: `unavailable`\n"},
		"not_in_file": {"other", `{"status":"ok"}`, "- 표본 trace: `not_in_file`\n"},
		"no_file":     {"", "", "- 표본 trace: `not_requested`\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newIssueFixture(t)
			args := f.args(f.slow)
			if c.status != "" {
				fp := f.slow
				if c.fingerprint != "" {
					fp = c.fingerprint
				}
				path := filepath.Join(f.dir, "candidates.json")
				data := `{"schema":"` + candidatesSchema + `","candidates":[{"fingerprint":"` + fp + `","evidence":` + c.status + `}]}`
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				args = f.args(f.slow, "--candidates", path)
			}
			out, _ := propose1(t, now, args)
			body, err := os.ReadFile(filepath.Join(f.proposals(), out.Proposal.ID+".body.md"))
			if err != nil || !strings.Contains(string(body), c.want) {
				t.Errorf("%v:\n%s", err, body)
			}
		})
	}
}

func TestProposeIssueRejects(t *testing.T) {
	cases := map[string]struct {
		prepare func(*testing.T, issueFixture) []string
		code    int
		span    bool
		msg     string
	}{
		"suppressed": {decided(func(s *candidate.Store, t *testing.T, fp string) error {
			return s.Suppress(t.Context(), fp, "picker", "이유", "2026-12-30", now)
		}), exitUsage, true, "suppressed"},
		"issued": {decided(func(s *candidate.Store, t *testing.T, fp string) error {
			return s.MarkIssued(t.Context(), fp, "picker", "#1", now)
		}), exitUsage, true, "issued"},
		"resolved": {decided(func(s *candidate.Store, t *testing.T, fp string) error {
			return s.Resolve(t.Context(), fp, "picker", "이유", now)
		}), exitUsage, true, "resolved"},
		"log_without_route": {func(_ *testing.T, f issueFixture) []string { return f.args(f.logNoRoute) },
			exitUsage, true, "엔드포인트가 없음"},
		"no_person": {func(_ *testing.T, f issueFixture) []string { return f.args(f.slow, "--by", "") }, exitUsage, false, "사용법"},
		"not_person": {func(_ *testing.T, f issueFixture) []string { return f.args(f.slow, "--by", "person:Picker") },
			exitUsage, false, "사용법"},
		"unknown_fingerprint": {func(_ *testing.T, f issueFixture) []string { return f.args("nope") }, exitUsage, true, "모르는 지문"},
		"unknown_service": {func(t *testing.T, f issueFixture) []string {
			path := filepath.Join(f.dir, "targets.yaml")
			data := "schema: ops-board.issue_targets.v1\nid: issue-targets\ntargets:\n  - {service: other, tracker: github, container: a/b}\n"
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			return f.args(f.slow, "--targets", path)
		}, exitUsage, true, "서비스의 줄이 없음"},
		"bad_targets": {func(_ *testing.T, f issueFixture) []string { return f.args(f.slow, "--targets", muteRuleFile) },
			exitUsage, false, "rules"},
		"no_state_db": {func(_ *testing.T, f issueFixture) []string { return f.args(f.slow, "--state-db", f.db+".no") },
			exitFail, true, "후보 저장소 파일"},
		"bad_candidates": {func(_ *testing.T, f issueFixture) []string { return f.args(f.slow, "--candidates", targetsFile) },
			exitFail, true, "candidates 파일"},
		"other_schema": {func(t *testing.T, f issueFixture) []string {
			path := filepath.Join(f.dir, "candidates.json")
			if err := os.WriteFile(path, []byte(`{"schema":"ops-board.slow_candidates.v2","candidates":[]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			return f.args(f.slow, "--candidates", path)
		}, exitFail, true, "schema"},
		"no_out_dir": {func(_ *testing.T, f issueFixture) []string { return f.args(f.slow, "--out-dir", "") }, exitUsage, false, "사용법"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newIssueFixture(t)
			got := runAt(t, now, c.prepare(t, f)...)
			if got.code != c.code || got.stdout != "" || !strings.Contains(got.stderr, c.msg) {
				t.Errorf("%+v", got)
			}
			if len(f.files(t)) != 0 {
				t.Error("문서를 냄")
			}
			if n := len(spans(t, f.spans())); (n == 1) != c.span {
				t.Errorf("span %d개", n)
			}
			if _, err := os.Stat(f.db + ".no"); !os.IsNotExist(err) {
				t.Errorf("저장소를 만듦: %v", err)
			}
		})
	}
}

// decided는 느린 후보에 사람의 결정을 반영한 뒤의 인자를 만든다.
func decided(decide func(*candidate.Store, *testing.T, string) error) func(*testing.T, issueFixture) []string {
	return func(t *testing.T, f issueFixture) []string {
		t.Helper()
		store, err := candidate.Open(t.Context(), f.db)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(decide(store, t, f.slow), store.Close()); err != nil {
			t.Fatal(err)
		}
		return f.args(f.slow)
	}
}

func TestProposeIssueKeepsState(t *testing.T) {
	f := newIssueFixture(t)
	before := f.records(t)
	propose1(t, now.Add(time.Hour), f.args(f.slow))
	propose1(t, now.Add(time.Hour), f.args(f.logRoute))
	if got := f.records(t); !reflect.DeepEqual(got, before) {
		t.Errorf("%+v", got)
	}
}

func TestProposeIssueTwiceSameDay(t *testing.T) {
	f := newIssueFixture(t)
	first, _ := propose1(t, now, f.args(f.slow))
	again, _ := propose1(t, now.Add(time.Hour), f.args(f.slow))
	if again.Proposal.ID != first.Proposal.ID || len(f.files(t)) != 2 {
		t.Fatalf("%v %v %v", first.Proposal.ID, again.Proposal.ID, f.files(t))
	}
	// 같은 날 같은 container의 다른 후보는 다른 제안이다.
	other, _ := propose1(t, now, f.args(f.logRoute))
	if other.Proposal.ID == first.Proposal.ID || len(f.files(t)) != 4 {
		t.Errorf("%v %v", other.Proposal.ID, f.files(t))
	}
}

func TestProposeIssueOmitsEmptyLabels(t *testing.T) {
	f := newIssueFixture(t)
	path := filepath.Join(f.dir, "targets.yaml")
	data := "schema: ops-board.issue_targets.v1\nid: issue-targets\ntargets:\n  - {service: demo-shop, tracker: github, container: a/b, labels: []}\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	out, stdout := propose1(t, now, f.args(f.slow, "--targets", path))
	doc, err := os.ReadFile(filepath.Join(f.proposals(), out.Proposal.ID+".json"))
	if err != nil || strings.Contains(stdout, `"labels"`) || strings.Contains(string(doc), `"labels"`) {
		t.Errorf("%v %s", err, doc)
	}
}

func TestProposeRejectsCustomerScope(t *testing.T) {
	f := newIssueFixture(t)
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	for name, args := range map[string][]string{
		"issue": f.args(f.slow, "--data-scope", "customer"),
		"mute":  a.proposeArgs("--data-scope", "customer"),
	} {
		if got := runAt(t, now, args...); got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, "고객 데이터") {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if len(f.files(t)) != 0 || len(a.documents(t)) != 0 {
		t.Error("문서를 냄")
	}
}

func TestProposeIssueSubmitFailure(t *testing.T) {
	f := newIssueFixture(t)
	got := runAt(t, now, f.args(f.slow, "--out-dir", filepath.Join(f.db, "x"))...)
	if got.code != exitRecord {
		t.Fatalf("%+v", got)
	}
	wantAttrs(t, oneSpan(t, f.spans()), map[string]any{"bot.execution_status": "failure", "bot.ops_board.proposed": int64(0),
		"bot.proposed_action": nil, "bot.output_ref": outputRef(got.stdout)})
}

// stdout에 결과를 쓰지 못한 실행도 낸 제안이 없다.
func TestProposeStdoutFailure(t *testing.T) {
	broken := writerFunc(func([]byte) (int, error) { return 0, errors.New("broken") })
	mute := newAlertsFile(t)
	mute.noisy(t, "demo-shop-latency", 4)
	issue := newIssueFixture(t)
	block := newBlockDir(t)
	block.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	for name, c := range map[string]struct {
		at               time.Time
		args             []string
		proposals, spans string
	}{
		"mute":  {now, mute.proposeArgs(), mute.proposals(), mute.spans()},
		"issue": {now, issue.args(issue.slow), issue.proposals(), issue.spans()},
		"block": {blockAt, block.args(), block.proposals(), block.spans()},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr strings.Builder
			code := run(t.Context(), c.args, env{Stdout: broken, Stderr: &stderr,
				Now: func() time.Time { return c.at }, Getenv: func(string) string { return "" }})
			if code != exitRecord || !strings.Contains(stderr.String(), "결과 쓰기: broken") {
				t.Fatalf("%d %s", code, stderr.String())
			}
			if files, err := filepath.Glob(filepath.Join(c.proposals, "*")); err != nil || len(files) != 0 {
				t.Errorf("제안 파일: %v %v", files, err)
			}
			wantAttrs(t, oneSpan(t, c.spans), map[string]any{"bot.execution_status": "failure",
				"bot.ops_board.proposed": int64(0), "bot.proposed_action": nil, "bot.output_ref": nil})
		})
	}
}
