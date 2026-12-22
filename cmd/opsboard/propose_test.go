package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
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
	if out := decodePropose(t, runAt(t, now, a.proposeArgs()...)); out.Proposal == nil {
		t.Errorf("%+v", out)
	}
}

func TestProposeMuteSubmitFailure(t *testing.T) {
	a := newAlertsFile(t)
	a.noisy(t, "demo-shop-latency", 4)
	if got := runAt(t, now, a.proposeArgs("--out-dir", filepath.Join(a.path, "x"))...); got.code != exitRecord {
		t.Fatalf("%+v", got)
	}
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
