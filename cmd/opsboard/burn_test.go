package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const burnRuleFile = "../../rules/burn.yaml"

// fakePrometheus는 식에 따라 값을 내는 가짜 Prometheus다. 필드는 요청 사이에 바꾼다.
type fakePrometheus struct {
	total, good float64
	errored     float64 // 0이면 오류 시계열이 없음
	goodGone    bool    // good의 시계열이 없음
	failOn      int     // 이 순번의 요청 하나만 500. 0이면 실패 없음
	requests    int
	token       string
}

func (f *fakePrometheus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests++
	f.token = r.Header.Get("Authorization")
	if f.requests == f.failOn {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	expr := r.URL.Query().Get("query")
	var value float64
	switch {
	case strings.Contains(expr, "status_code="):
		value = -1
		if f.errored > 0 {
			value = f.errored
		}
	case strings.Contains(expr, "duration_milliseconds_bucket"):
		value = f.good
		if f.goodGone {
			value = -1
		}
	default:
		value = f.total
	}
	result := "[]"
	if value >= 0 {
		result = `[{"metric":{},"value":[1,"` + strconv.FormatFloat(value, 'f', -1, 64) + `"]}]`
	}
	_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":`+result+`}}`)
}

func startPrometheus(t *testing.T, f *fakePrometheus) string {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL
}

type burnDirs struct{ url, alerts, spans string }

func newBurnDirs(t *testing.T, f *fakePrometheus) burnDirs {
	t.Helper()
	dir := t.TempDir()
	return burnDirs{url: startPrometheus(t, f), alerts: filepath.Join(dir, "alerts.db"), spans: filepath.Join(dir, "spans.jsonl")}
}

func (d burnDirs) args(more ...string) []string {
	out := []string{"burn", "--prometheus", d.url, "--rules", burnRuleFile, "--alerts-db", d.alerts, "--spans-out", d.spans,
		"--bot-version", "test", "--trigger", "human", "--data-scope", "internal"}
	return append(out, more...)
}

type burnJSON struct {
	Schema string
	AsOf   string `json:"as_of"`
	Rule   struct{ ID, Version string }
	SLOs   []struct {
		ID      string
		Verdict string
		Windows []struct {
			Long    string
			LongBad *int64 `json:"long_bad"`
			State   string
		}
	} `json:"slos"`
	Notices []struct {
		ID         string `json:"notice_id"`
		Kind       string
		Subject    string
		Service    string
		Severity   string
		Code       string
		Occurrence int
	}
}

func decodeBurn(t *testing.T, s string) burnJSON {
	t.Helper()
	var out burnJSON
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return out
}

func (b burnJSON) verdicts() string {
	var out []string
	for _, s := range b.SLOs {
		out = append(out, s.ID+"="+s.Verdict)
	}
	return strings.Join(out, " ")
}

func TestBurnAlertsOnceAndResolves(t *testing.T) {
	f := &fakePrometheus{total: 1000, good: 750}
	d := newBurnDirs(t, f)
	got := runAt(t, now, d.args()...)
	out := decodeBurn(t, got.stdout)
	if got.code != exitOK || out.verdicts() != "demo-shop-latency=page demo-shop-errors=ok" {
		t.Fatalf("%+v", got)
	}
	if out.Schema != "ops-board.burn.v1" || out.AsOf != "2026-12-22T00:30:00Z" || out.Rule.ID != "slo-burn" || len(out.Rule.Version) != 16 ||
		*out.SLOs[0].Windows[0].LongBad != 250 {
		t.Errorf("%s", got.stdout)
	}
	if n := out.Notices; len(n) != 1 || n[0].Subject != "demo-shop-latency" || n[0].Service != "demo-shop" ||
		n[0].Severity != "page" || n[0].Code != "burn_1h_5m" || n[0].Kind != "fired" {
		t.Errorf("notices: %s", got.stdout)
	}
	s := oneSpan(t, d.spans)
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	wantAttrs(t, s, map[string]any{"bot.execution_status": "success", "bot.task_key": "burn:2026-12-22T00:30:00Z",
		"bot.rule_id": "slo-burn", "bot.ops_board.command": "burn", "bot.ops_board.slos": int64(2),
		"bot.ops_board.page": int64(1), "bot.ops_board.ticket": int64(0), "bot.ops_board.stopped": int64(0),
		"bot.ops_board.low_traffic": int64(0), "bot.ops_board.no_data": int64(0), "bot.ops_board.notices": int64(1),
		"bot.ops_board.muted": int64(0)})

	// 같은 발생은 다시 내지 않고, 정상이 된 뒤 다시 걸리면 새 발생이다.
	got = runAt(t, now.Add(time.Minute), d.args()...)
	if got.code != exitOK || !strings.Contains(got.stdout, `"notices":[]`) {
		t.Errorf("%+v", got)
	}
	f.good = 1000
	if got = runAt(t, now.Add(2*time.Minute), d.args()...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	f.good = 750
	n := decodeBurn(t, runAt(t, now.Add(3*time.Minute), d.args()...).stdout).Notices
	if len(n) != 1 || n[0].Occurrence != 2 {
		t.Errorf("%+v", n)
	}
}

// keepsAlert는 before로 연 알림이 broken 실행 뒤에도 같은 발생으로 열려 있는지 본다.
func keepsAlert(t *testing.T, broken func(*fakePrometheus), check func(result, burnDirs)) {
	t.Helper()
	f := &fakePrometheus{total: 1000, good: 750}
	d := newBurnDirs(t, f)
	if got := runAt(t, now, d.args()...); got.code != exitOK || len(decodeBurn(t, got.stdout).Notices) != 1 {
		t.Fatalf("%+v", got)
	}
	healthy := *f
	broken(f)
	check(runAt(t, now.Add(time.Minute), d.args()...), d)
	*f = healthy
	f.requests = 0
	// 해소됐다면 다시 걸린 것이 새 발생의 알림으로 나온다.
	got := runAt(t, now.Add(2*time.Minute), d.args()...)
	if got.code != exitOK || len(decodeBurn(t, got.stdout).Notices) != 0 {
		t.Errorf("알림이 해소됨: %+v", got)
	}
}

func TestBurnQueryFailureKeepsAlert(t *testing.T) {
	// 첫 SLO의 조회는 정상(좋음)으로 끝나고 둘째 SLO에서 실패한다.
	keepsAlert(t, func(f *fakePrometheus) { f.good, f.failOn, f.requests = 1000, 13, 0 }, func(got result, d burnDirs) {
		if got.code != exitFail || got.stdout != "" || !strings.Contains(got.stderr, "http_500") {
			t.Errorf("%+v", got)
		}
		all := spans(t, d.spans)
		if len(all) != 2 || all[1]["bot.execution_status"] != "failure" {
			t.Errorf("%v", all)
		}
	})
}

func TestBurnNoDataKeepsAlertAndExits3(t *testing.T) {
	keepsAlert(t, func(f *fakePrometheus) { f.goodGone = true }, func(got result, d burnDirs) {
		out := decodeBurn(t, got.stdout)
		if got.code != exitUndecidable || out.verdicts() != "demo-shop-latency=no_data demo-shop-errors=ok" ||
			out.SLOs[0].Windows[0].LongBad != nil || !strings.Contains(got.stdout, `"long_bad":null`) {
			t.Errorf("%+v", got)
		}
		wantAttrs(t, spans(t, d.spans)[1], map[string]any{"bot.execution_status": "undecidable", "bot.ops_board.no_data": int64(1)})
	})
}

func TestBurnLowTrafficKeepsAlert(t *testing.T) {
	keepsAlert(t, func(f *fakePrometheus) { f.total, f.good = 10, 10 }, func(got result, _ burnDirs) {
		if got.code != exitOK || decodeBurn(t, got.stdout).verdicts() != "demo-shop-latency=low_traffic demo-shop-errors=low_traffic" {
			t.Errorf("%+v", got)
		}
	})
}

func TestBurnNoticeRepeatsAfterWriteFailure(t *testing.T) {
	d := newBurnDirs(t, &fakePrometheus{total: 1000, good: 750})
	missing := filepath.Join(t.TempDir(), "no-such-dir", "out.json")
	if got := runAt(t, now, d.args("--out", missing)...); got.code != exitRecord {
		t.Fatalf("%+v", got)
	}
	if got := runAt(t, now, d.args()...); got.code != exitOK || len(decodeBurn(t, got.stdout).Notices) != 1 {
		t.Fatalf("알림을 잃음: %+v", got)
	}
}

func TestBurnSendsToken(t *testing.T) {
	f := &fakePrometheus{total: 1000, good: 1000}
	d := newBurnDirs(t, f)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), d.args(), env{Stdout: &stdout, Stderr: &stderr, Now: func() time.Time { return now },
		Getenv: func(k string) string { return map[string]string{"OPSBOARD_PROMETHEUS_TOKEN": "secret"}[k] }})
	if code != exitOK || f.token != "Bearer secret" || f.requests != 22 {
		t.Fatalf("%q %d %d %s", f.token, f.requests, code, stderr.String())
	}
}

func TestBurnUsage(t *testing.T) {
	f := &fakePrometheus{}
	d := newBurnDirs(t, f)
	for name, more := range map[string][]string{
		"no_prometheus": {"--prometheus", ""},
		"bad_url":       {"--prometheus", "prom:9090"},
		"no_alerts_db":  {"--alerts-db", ""},
		"bad_rule":      {"--rules", ruleFile},
		"no_rule":       {"--rules", "nope.yaml"},
		"bad_trigger":   {"--trigger", "cron"},
		"bad_timeout":   {"--timeout", "0s"},
		"positional":    {"extra"},
	} {
		got := runAt(t, now, d.args(more...)...)
		if got.code != exitUsage || got.stdout != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if f.requests != 0 || len(spans(t, d.spans)) != 0 {
		t.Errorf("실행함: %d", f.requests)
	}
	if _, err := os.Stat(d.alerts); !os.IsNotExist(err) {
		t.Errorf("알림 저장소를 만듦: %v", err)
	}
}

// fakeAlertmanager는 body를 음소거 목록으로 낸다. 빈 문자열이면 500이다.
func fakeAlertmanager(t *testing.T, body *string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if *body == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, *body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const latencySilence = `[{"id":"s1","startsAt":"2026-12-22T00:00:00Z","endsAt":"2026-12-22T01:00:00Z",
	"matchers":[{"name":"alertname","value":"slo-burn","isRegex":false},{"name":"subject","value":"demo-shop-latency","isRegex":false}]}]`

type muteJSON struct {
	Notices []struct {
		Kind string
	}
	Muted []struct {
		Notice struct {
			Subject, Severity, Kind string
		}
		SilenceID string `json:"silence_id"`
		Until     string
	}
	MuteChecked bool `json:"mute_checked"`
}

func decodeMute(t *testing.T, s string) muteJSON {
	t.Helper()
	var out muteJSON
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return out
}

func TestBurnMutedUntilExpiry(t *testing.T) {
	d := newBurnDirs(t, &fakePrometheus{total: 1000, good: 750})
	body := latencySilence
	am := fakeAlertmanager(t, &body)
	got := runAt(t, now, d.args("--alertmanager", am)...)
	out := decodeMute(t, got.stdout)
	if got.code != exitOK || !out.MuteChecked || len(out.Notices) != 0 || len(out.Muted) != 1 ||
		out.Muted[0].Notice.Subject != "demo-shop-latency" || out.Muted[0].SilenceID != "s1" ||
		out.Muted[0].Until != "2026-12-22T01:00:00Z" {
		t.Fatalf("%+v", got)
	}
	wantAttrs(t, oneSpan(t, d.spans), map[string]any{"bot.ops_board.notices": int64(0), "bot.ops_board.muted": int64(1)})
	// 음소거가 유효한 동안에는 몇 번째 실행이든 만료로 읽히지 않는다.
	if out.Muted[0].Notice.Kind != "muted" {
		t.Errorf("첫 실행의 kind = %q", out.Muted[0].Notice.Kind)
	}
	second := decodeMute(t, runAt(t, now.Add(time.Minute), d.args("--alertmanager", am)...).stdout)
	if len(second.Muted) != 1 || second.Muted[0].Notice.Kind != "muted" {
		t.Errorf("두 번째 실행: %+v", second)
	}

	body = "[]"
	out = decodeMute(t, runAt(t, now.Add(time.Hour), d.args("--alertmanager", am)...).stdout)
	if len(out.Muted) != 0 || len(out.Notices) != 1 || out.Notices[0].Kind != "mute_expired" {
		t.Errorf("%+v", out)
	}
	if out = decodeMute(t, runAt(t, now.Add(2*time.Hour), d.args("--alertmanager", am)...).stdout); len(out.Notices) != 0 {
		t.Errorf("다시 냄: %+v", out)
	}
}

func TestBurnSilenceFailureStillNotifies(t *testing.T) {
	d := newBurnDirs(t, &fakePrometheus{total: 1000, good: 750})
	body := ""
	got := runAt(t, now, d.args("--alertmanager", fakeAlertmanager(t, &body))...)
	out := decodeMute(t, got.stdout)
	if got.code != exitOK || out.MuteChecked || len(out.Notices) != 1 || !strings.Contains(got.stderr, "http_500") {
		t.Errorf("%+v", got)
	}
}

func TestBurnAlertmanagerUsage(t *testing.T) {
	d := newBurnDirs(t, &fakePrometheus{})
	if got := runAt(t, now, d.args("--alertmanager", "am:9093")...); got.code != exitUsage {
		t.Errorf("%+v", got)
	}
	// 주지 않으면 확인하지 않은 것으로 낸다.
	d = newBurnDirs(t, &fakePrometheus{total: 1000, good: 1000})
	if got := runAt(t, now, d.args()...); !strings.Contains(got.stdout, `"muted":[],"mute_checked":false`) || got.stderr != "" {
		t.Errorf("%+v", got)
	}
}

// 함께 낸 알림의 표시가 음소거한 알림까지 내보낸 것으로 남기지 않는다.
func TestBurnMutedNotMarkedWithOthers(t *testing.T) {
	d := newBurnDirs(t, &fakePrometheus{total: 1000, good: 750, errored: 500})
	body := latencySilence
	am := fakeAlertmanager(t, &body)
	out := decodeMute(t, runAt(t, now, d.args("--alertmanager", am)...).stdout)
	if len(out.Muted) != 1 || len(out.Notices) != 1 {
		t.Fatalf("%+v", out)
	}
	body = "[]"
	out = decodeMute(t, runAt(t, now.Add(time.Hour), d.args("--alertmanager", am)...).stdout)
	if len(out.Notices) != 1 || out.Notices[0].Kind != "mute_expired" {
		t.Errorf("%+v", out)
	}
}
