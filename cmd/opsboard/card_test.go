package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
)

type cardDirs struct{ prometheus, tempo, alerts, spans, fingerprint string }

// newCardDirs는 burn으로 연 알림 하나와 빈 결과만 내는 Prometheus, 500을 내는 Tempo를 만든다.
func newCardDirs(t *testing.T) cardDirs {
	t.Helper()
	d := newBurnDirs(t, &fakePrometheus{total: 1000, good: 750})
	if got := runAt(t, now, d.args()...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind := "vector"
		if strings.HasSuffix(r.URL.Path, "query_range") {
			kind = "matrix"
		}
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"`+kind+`","result":[]}}`)
	}))
	t.Cleanup(prom.Close)
	tempo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(tempo.Close)
	return cardDirs{prom.URL, tempo.URL, d.alerts, filepath.Join(t.TempDir(), "spans.jsonl"),
		alert.Fingerprint("slo-burn", "demo-shop-latency")}
}

func (d cardDirs) args(more ...string) []string {
	out := []string{"card", "--alerts-db", d.alerts, "--fingerprint", d.fingerprint, "--rules", "../../rules/card.yaml",
		"--burn-rules", burnRuleFile, "--prometheus", d.prometheus, "--spans-out", d.spans,
		"--bot-version", "test", "--trigger", "human", "--data-scope", "internal"}
	return append(out, more...)
}

func TestCardCommand(t *testing.T) {
	d := newCardDirs(t)
	got := runAt(t, now.Add(20*time.Second), d.args("--tempo", d.tempo)...)
	want := `"items":{"series":{"status":"empty"},"traces":{"status":"failed","reason":"http_500"},"compare":{"status":"empty"},` +
		`"deploys":{"status":"empty","note":"rollback_not_shown"},"pods":{"status":"empty"}}}`
	if got.code != exitOK || !strings.Contains(got.stdout, want) || !strings.Contains(got.stdout, `"schema":"ops-board.alert_card.v1"`) ||
		!strings.Contains(got.stdout, `"built_at":"2026-12-22T00:30:20Z"`) || !strings.Contains(got.stderr, "traces 조회 실패: http_500") {
		t.Fatalf("%+v", got)
	}
	s := oneSpan(t, d.spans)
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	wantAttrs(t, s, map[string]any{"bot.execution_status": "success", "bot.task_key": "card:" + d.fingerprint,
		"bot.rule_id": "alert-card", "bot.ops_board.command": "card", "bot.ops_board.items_ok": int64(0),
		"bot.ops_board.items_empty": int64(4), "bot.ops_board.items_failed": int64(1),
		"bot.ops_board.items_not_configured": int64(0)})

	got = runAt(t, now, d.args()...)
	if got.code != exitOK || !strings.Contains(got.stdout, `"traces":{"status":"not_configured"}`) {
		t.Errorf("%+v", got)
	}
}

// 해소된 뒤에는 마지막 발생의 카드를 낸다.
func TestCardUsesLastOccurrence(t *testing.T) {
	d := newCardDirs(t)
	store, err := alert.Open(t.Context(), d.alerts)
	if err != nil {
		t.Fatal(err)
	}
	sig := alert.Signal{RuleID: "slo-burn", RuleVersion: "v", Subject: "demo-shop-latency", State: alert.OK}
	for i, state := range []alert.SignalState{alert.OK, alert.Firing, alert.OK} {
		sig.State, sig.Severity, sig.Code = state, alert.Ticket, "c"
		if err := store.Observe(t.Context(), []alert.Signal{sig}, now.Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	got := runAt(t, now.Add(time.Hour), d.args()...)
	if got.code != exitOK || !strings.Contains(got.stdout, `"occurrence":2`) || !strings.Contains(got.stdout, `"fired_at":"2026-12-22T00:32:00Z"`) {
		t.Fatalf("%+v", got)
	}
}

func TestCardFailures(t *testing.T) {
	d := newCardDirs(t)
	for name, more := range map[string][]string{
		"no_alerts_db":    {"--alerts-db", ""},
		"no_fingerprint":  {"--fingerprint", ""},
		"bad_fingerprint": {"--fingerprint", "abc"},
		"no_rule":         {"--rules", "nope.yaml"},
		"bad_rule":        {"--rules", burnRuleFile},
		"bad_burn_rule":   {"--burn-rules", ruleFile},
		"no_prometheus":   {"--prometheus", ""},
		"bad_prometheus":  {"--prometheus", "prom:9090"},
		"bad_tempo":       {"--tempo", "tempo:3200"},
		"bad_trigger":     {"--trigger", "cron"},
		"bad_timeout":     {"--timeout", "0s"},
		"positional":      {"extra"},
	} {
		if got := runAt(t, now, d.args(more...)...); got.code != exitUsage || got.stdout != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if len(spans(t, d.spans)) != 0 {
		t.Error("실행 전 오류에 span")
	}

	got := runAt(t, now, d.args("--fingerprint", strings.Repeat("0", 64))...)
	if got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, "없는 지문") {
		t.Errorf("%+v", got)
	}
	missing := filepath.Join(t.TempDir(), "none.db")
	got = runAt(t, now, d.args("--alerts-db", missing)...)
	if got.code != exitFail || got.stdout != "" {
		t.Errorf("%+v", got)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("저장소를 만듦: %v", err)
	}
	all := spans(t, d.spans)
	if len(all) != 2 {
		t.Fatalf("span %d개", len(all))
	}
	for i, fingerprint := range []string{strings.Repeat("0", 64), d.fingerprint} {
		wantAttrs(t, all[i], map[string]any{"bot.execution_status": "failure", "bot.task_key": "card:" + fingerprint,
			"bot.output_ref": nil})
	}
}
