package card

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/metrics"
	"github.com/bot-loop/ops-board/rules"
)

var (
	fired = time.Date(2026, 12, 22, 4, 6, 0, 0, time.UTC)
	now   = fired.Add(20 * time.Second)
)

type replicaSet struct {
	name, deployment string
	created          time.Time
}

type pod struct {
	name, replicaSet, ready, waiting string
	restarts                         float64
}

type trace struct {
	id    string
	nanos int64
}

// fake는 Prometheus와 Tempo를 흉내 낸다. 두 서버가 받은 경로를 남긴다.
type fake struct {
	fail        string // 이 문자열이 든 조회만 500
	replicaSets []replicaSet
	pods        []pod
	traces      []trace
	total, good float64
	noData      bool // 모든 Prometheus 결과와 trace가 빔
	noGood      bool
	noBefore    bool // compare_offset 전 자료가 없음
	noStatus    bool // kube_pod_status_ready만 빔

	mu       sync.Mutex
	requests []string
	ranges   []string // 범위 조회와 trace 검색의 경로, 시작, 끝, 상한
}

func newFake() *fake {
	return &fake{
		total: 1000, good: 750,
		replicaSets: []replicaSet{
			{"demo-shop-old", "demo-shop", fired.Add(-48 * time.Hour)},
			{"demo-shop-new", "demo-shop", fired.Add(-time.Hour)},
			{"demo-shop-worker-1", "demo-shop-worker", fired.Add(-2 * time.Hour)},
		},
		pods: []pod{
			{"demo-shop-new-a", "demo-shop-new", "true", "", 1},
			{"demo-shop-new-b", "demo-shop-new", "false", "CrashLoopBackOff", 3},
			{"demo-shop-worker-1-x", "demo-shop-worker-1", "true", "ImagePullBackOff", 9},
		},
		traces: []trace{{"0000000000000000000000000000000a", 1_200_424_000}},
	}
}

func (f *fake) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	if q := r.URL.Query(); q.Has("start") {
		f.ranges = append(f.ranges, strings.Join([]string{r.URL.Path, q.Get("start"), q.Get("end"), q.Get("limit")}, " "))
	}
}

var ownerName = regexp.MustCompile(`owner_name="([^"]*)"`)

type row struct {
	labels map[string]string
	value  float64
}

// rows는 식에 맞는 즉시 조회 결과다. owner_name 조건이 있으면 그 값만 낸다.
func (f *fake) rows(expr string, at time.Time) []row {
	var out []row
	owner := ownerName.FindStringSubmatch(expr)
	switch {
	case f.noData, f.noBefore && at.Before(fired.Add(-24*time.Hour)):
	case f.noStatus && strings.HasPrefix(expr, "kube_pod_status_ready"):
	case strings.HasPrefix(expr, "kube_replicaset_owner"):
		for _, rs := range f.replicaSets {
			if owner == nil || owner[1] == rs.deployment {
				out = append(out, row{map[string]string{"replicaset": rs.name, "owner_name": rs.deployment}, 1})
			}
		}
	case strings.HasPrefix(expr, "kube_replicaset_created"):
		for _, rs := range f.replicaSets {
			out = append(out, row{map[string]string{"replicaset": rs.name}, float64(rs.created.Unix())})
		}
	case strings.HasPrefix(expr, "kube_pod_owner"):
		for _, p := range f.pods {
			out = append(out, row{map[string]string{"pod": p.name, "owner_name": p.replicaSet}, 1})
		}
	case strings.HasPrefix(expr, "kube_pod_status_ready"):
		for _, p := range f.pods {
			for _, condition := range []string{"true", "false"} {
				v := 0.0
				if condition == p.ready {
					v = 1
				}
				out = append(out, row{map[string]string{"pod": p.name, "condition": condition}, v})
			}
		}
	case strings.HasPrefix(expr, "increase(kube_pod_container_status_restarts_total"):
		for _, p := range f.pods {
			out = append(out, row{map[string]string{"pod": p.name}, p.restarts})
		}
	case strings.HasPrefix(expr, "kube_pod_container_status_waiting_reason"):
		for _, p := range f.pods {
			if p.waiting != "" {
				out = append(out, row{map[string]string{"pod": p.name, "reason": p.waiting}, 1})
			}
		}
	case strings.Contains(expr, "_bucket"):
		if !f.noGood {
			out = []row{{nil, f.good}}
		}
	case strings.Contains(expr, "status_code="):
	default:
		out = []row{{nil, f.total}}
	}
	return out
}

func (f *fake) prometheus(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	q := r.URL.Query()
	expr := q.Get("query")
	if f.fail != "" && strings.Contains(expr, f.fail) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var at int64
	_, _ = fmt.Sscan(q.Get("time")+q.Get("end"), &at)
	matrix := r.URL.Path == "/api/v1/query_range"
	result := []map[string]any{}
	for _, row := range f.rows(expr, time.Unix(at, 0)) {
		one := []any{at, fmt.Sprintf("%f", row.value)}
		if matrix {
			result = append(result, map[string]any{"metric": row.labels, "values": []any{[]any{at - 300, one[1]}, one}})
		} else {
			result = append(result, map[string]any{"metric": row.labels, "value": one})
		}
	}
	kind := "vector"
	if matrix {
		kind = "matrix"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": kind, "result": result}})
}

func (f *fake) tempo(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	if f.fail == "tempo" {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var parts []string
	if !f.noData {
		for _, tr := range f.traces {
			parts = append(parts, fmt.Sprintf(`{"traceID":"%s","spanSets":[{"spans":[{"spanID":"00f067aa0ba902b7","durationNanos":"%d"}]}]}`, tr.id, tr.nanos))
		}
	}
	_, _ = io.WriteString(w, `{"traces":[`+strings.Join(parts, ",")+`]}`)
}

func sources(t *testing.T, f *fake) Sources {
	t.Helper()
	prom := httptest.NewServer(http.HandlerFunc(f.prometheus))
	t.Cleanup(prom.Close)
	tempo := httptest.NewServer(http.HandlerFunc(f.tempo))
	t.Cleanup(tempo.Close)
	p, err := metrics.NewPrometheus(prom.URL, "", prom.Client())
	if err != nil {
		t.Fatal(err)
	}
	tr, err := evidence.NewTempo(tempo.URL, "", tempo.Client())
	if err != nil {
		t.Fatal(err)
	}
	return Sources{Metrics: p, Traces: tr}
}

func repoRules(t *testing.T) (rules.Card, rules.Burn) {
	t.Helper()
	open := func(name string) *os.File {
		f, err := os.Open("../rules/" + name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	c, err := rules.LoadCard(open("card.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := rules.LoadBurn(open("burn.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return c, b
}

func occurrence(subject string) alert.Occurrence {
	return alert.Occurrence{Fingerprint: alert.Fingerprint("slo-burn", subject), Number: 1, RuleID: "slo-burn",
		Subject: subject, Service: "demo-shop", Severity: alert.Page, Code: "burn_1h_5m", FiredAt: fired}
}

func build(t *testing.T, f *fake) Card {
	t.Helper()
	rule, burn := repoRules(t)
	return Build(t.Context(), sources(t, f), rule, burn, occurrence("demo-shop-latency"), now)
}

func statuses(c Card) string {
	var out []string
	for _, s := range c.Items.States() {
		out = append(out, strings.TrimSuffix(string(s.Status)+":"+s.Reason, ":"))
	}
	return strings.Join(out, " ")
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCardHasFiveItems(t *testing.T) {
	c := build(t, newFake())
	var raw struct {
		Items map[string]struct{ Status string }
	}
	if err := json.Unmarshal([]byte(asJSON(t, c)), &raw); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(raw.Items)); !slices.Equal(got, []string{"compare", "deploys", "pods", "series", "traces"}) {
		t.Fatal(got)
	}
	if statuses(c) != "ok ok ok ok ok" {
		t.Fatal(statuses(c), asJSON(t, c))
	}
	for name, pair := range map[string][2]string{
		"series": {asJSON(t, c.Items.Series), `{"status":"ok","step":"5m0s","points":[` +
			`{"at":"2026-12-22T04:01:20Z","requests":1000,"bad_ratio":0.25},{"at":"2026-12-22T04:06:20Z","requests":1000,"bad_ratio":0.25}]}`},
		"traces":  {asJSON(t, c.Items.Traces), `{"status":"ok","matches":[{"trace_id":"0000000000000000000000000000000a","duration_ms":1200.424}],"note":"among_searched"}`},
		"compare": {asJSON(t, c.Items.Compare), `{"status":"ok","now":{"requests":1000,"bad_ratio":0.25},"before":{"requests":1000,"bad_ratio":0.25}}`},
		"deploys": {asJSON(t, c.Items.Deploys), `{"status":"ok","replicasets":[{"name":"demo-shop-new","created_at":"2026-12-22T03:06:00Z"}],"note":"rollback_not_shown"}`},
		"pods":    {asJSON(t, c.Items.Pods), `{"status":"ok","ready":1,"total":2,"restarts":4,"waiting":{"CrashLoopBackOff":1}}`},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: %s", name, pair[0])
		}
	}
	if c.Schema != "ops-board.alert_card.v1" || c.FiredAt != "2026-12-22T04:06:00Z" || c.BuiltAt != "2026-12-22T04:06:20Z" || c.Occurrence != 1 {
		t.Errorf("%+v", c)
	}
}

func TestCardShowsFailedItem(t *testing.T) {
	for name, c := range map[string]struct{ fail, want string }{
		// 범위 조회의 step과 비교 창은 식의 길이로 갈린다.
		"series":  {"[300s]", "failed:http_500 ok ok ok ok"},
		"traces":  {"tempo", "ok failed:http_500 ok ok ok"},
		"compare": {"[3600s]", "ok ok failed:http_500 ok ok"},
		"deploys": {"kube_replicaset_created", "ok ok ok failed:http_500 ok"},
		"pods":    {"kube_pod_status_ready", "ok ok ok ok failed:http_500"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.fail = c.fail
			got := build(t, f)
			if statuses(got) != c.want {
				t.Fatal(statuses(got))
			}
			if got.Items.Deploys.Note != "rollback_not_shown" {
				t.Error(got.Items.Deploys)
			}
		})
	}
}

// 항목 안의 뒤 조회가 실패해도 failed다. 앞 조회만의 결과를 ok로 내지 않는다.
func TestCardPartialQueryIsFailed(t *testing.T) {
	for fail, want := range map[string]string{
		"_bucket":          "failed:http_500 ok failed:http_500 ok ok",
		"replicaset_owner": "ok ok ok failed:http_500 failed:http_500",
		"kube_pod_owner":   "ok ok ok ok failed:http_500",
		"restarts_total":   "ok ok ok ok failed:http_500",
		"waiting_reason":   "ok ok ok ok failed:http_500",
	} {
		f := newFake()
		f.fail = fail
		if got := statuses(build(t, f)); got != want {
			t.Errorf("%s: %s", fail, got)
		}
	}
}

func TestCardEmptyIsNotFailed(t *testing.T) {
	f := newFake()
	f.noData = true
	c := build(t, f)
	if statuses(c) != "empty empty empty empty empty" {
		t.Fatal(statuses(c))
	}
	if got := asJSON(t, c.Items.Pods); got != `{"status":"empty"}` {
		t.Error(got)
	}

	// 배포의 파드가 없거나 준비 상태의 시계열이 없으면 0/0이 아니라 empty다.
	for name, change := range map[string]func(*fake){
		"no_pods":   func(f *fake) { f.pods = f.pods[2:] },
		"no_status": func(f *fake) { f.noStatus = true },
	} {
		f = newFake()
		change(f)
		if got := asJSON(t, build(t, f).Items.Pods); got != `{"status":"empty"}` {
			t.Errorf("%s: %s", name, got)
		}
	}

	f = newFake()
	f.noBefore = true
	c = build(t, f)
	if statuses(c) != "ok ok empty ok ok" || c.Items.Compare.Now == nil || c.Items.Compare.Before != nil {
		t.Error(statuses(c), asJSON(t, c.Items.Compare))
	}
}

// good의 시계열이 없으면 비율을 모른다. errors의 시계열이 없으면 오류 0건이다.
func TestCardMissingBadSeries(t *testing.T) {
	f := newFake()
	f.noGood = true
	c := build(t, f)
	if c.Items.Compare.Now.BadRatio != nil || c.Items.Series.Points[0].BadRatio != nil {
		t.Error(asJSON(t, c.Items))
	}
	rule, burn := repoRules(t)
	c = Build(t.Context(), sources(t, newFake()), rule, burn, occurrence("demo-shop-errors"), now)
	if r := c.Items.Compare.Now.BadRatio; r == nil || *r != 0 {
		t.Error(asJSON(t, c.Items.Compare))
	}
	f = newFake()
	f.total = 0
	if c = build(t, f); c.Items.Compare.Now.BadRatio != nil {
		t.Error("요청 0의 비율", asJSON(t, c.Items.Compare))
	}
}

func TestCardNotConfigured(t *testing.T) {
	rule, burn := repoRules(t)
	all := "not_configured not_configured not_configured not_configured not_configured"
	f := newFake()
	src := sources(t, f)
	collect := occurrence("demo-shop-latency")
	collect.RuleID = "collect-freshness"
	noSLO := burn
	noSLO.SLOs = nil
	for name, got := range map[string]Card{
		"other_rule":  Build(t.Context(), src, rule, burn, collect, now),
		"no_target":   Build(t.Context(), src, rule, burn, occurrence("other"), now),
		"no_slo":      Build(t.Context(), src, rule, noSLO, occurrence("demo-shop-latency"), now),
		"no_backends": Build(t.Context(), Sources{}, rule, burn, occurrence("demo-shop-latency"), now),
	} {
		if statuses(got) != all {
			t.Errorf("%s: %s", name, statuses(got))
		}
	}
	if len(f.requests) != 0 {
		t.Error(f.requests)
	}
	bare := rule
	bare.Targets = slices.Clone(rule.Targets)
	bare.Targets[0].Namespace, bare.Targets[0].Deployment = "", ""
	if got := statuses(Build(t.Context(), src, bare, burn, occurrence("demo-shop-latency"), now)); got != "ok ok ok not_configured not_configured" {
		t.Error(got)
	}
}

type deny struct{ calls *[]string }

func (d deny) RoundTrip(r *http.Request) (*http.Response, error) {
	*d.calls = append(*d.calls, r.URL.String())
	return nil, errors.New("기본 전송은 쓰지 않음")
}

// 모델 호출 0회: 설정한 두 곳의 읽기 경로만 부르고 기본 전송은 쓰지 않는다.
func TestCardQueriesOnlyConfiguredBackends(t *testing.T) {
	var leaked []string
	saved := http.DefaultTransport
	http.DefaultTransport = deny{&leaked}
	t.Cleanup(func() { http.DefaultTransport = saved })

	f := newFake()
	if c := build(t, f); statuses(c) != "ok ok ok ok ok" {
		t.Fatal(statuses(c))
	}
	if len(leaked) != 0 {
		t.Error(leaked)
	}
	for _, r := range f.requests {
		if r != "GET /api/v1/query" && r != "GET /api/v1/query_range" && r != "GET /api/search" {
			t.Error(r)
		}
	}
}

// 시계열과 trace는 알림 range 전부터 지금까지를 읽는다. trace는 상한까지 받아 그중 긴 것을 고른다.
func TestCardQueryRanges(t *testing.T) {
	f := newFake()
	rule, _ := repoRules(t)
	build(t, f)
	window := fmt.Sprintf("%d %d ", fired.Add(-rule.Range).Unix(), now.Unix())
	series := "/api/v1/query_range " + window
	search := "/api/search " + window + fmt.Sprint(rules.MaxCardTraces)
	if want := []string{series, series, search}; !slices.Equal(f.ranges, want) {
		t.Errorf("got %q, 기대 %q", f.ranges, want)
	}
}

// 원인 문장이 들어갈 자리가 없게 출력의 키를 고정한다.
func TestCardKeysAreFixed(t *testing.T) {
	keys := map[string]bool{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				keys[prefix+k] = true
				walk(prefix+k+".", child)
			}
		case []any:
			for _, child := range v {
				walk(prefix, child)
			}
		}
	}
	failed := newFake()
	failed.fail = "tempo"
	for _, f := range []*fake{newFake(), failed} {
		var v any
		if err := json.Unmarshal([]byte(asJSON(t, build(t, f))), &v); err != nil {
			t.Fatal(err)
		}
		walk("", v)
	}
	want := strings.Fields(`built_at code fingerprint fired_at items occurrence rule_id schema service severity subject
		items.compare items.compare.before items.compare.before.bad_ratio items.compare.before.requests items.compare.now
		items.compare.now.bad_ratio items.compare.now.requests items.compare.status
		items.deploys items.deploys.note items.deploys.replicasets items.deploys.replicasets.created_at
		items.deploys.replicasets.name items.deploys.status
		items.pods items.pods.ready items.pods.restarts items.pods.status items.pods.total items.pods.waiting
		items.pods.waiting.CrashLoopBackOff
		items.series items.series.points items.series.points.at items.series.points.bad_ratio items.series.points.requests
		items.series.status items.series.step
		items.traces items.traces.matches items.traces.matches.duration_ms items.traces.matches.trace_id items.traces.note
		items.traces.reason items.traces.status`)
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestCardTraceOrderIsStable(t *testing.T) {
	ids := func(traces []trace) string {
		f := newFake()
		f.traces = traces
		var out []string
		for _, m := range build(t, f).Items.Traces.Matches {
			out = append(out, m.TraceID[31:])
		}
		return strings.Join(out, "")
	}
	in := []trace{
		{"00000000000000000000000000000001", 1e9},
		{"00000000000000000000000000000004", 3e9},
		{"00000000000000000000000000000002", 2e9},
		{"00000000000000000000000000000003", 3e9},
	}
	if got := ids(in); got != "342" {
		t.Error(got)
	}
	slices.Reverse(in)
	if got := ids(in); got != "342" {
		t.Error(got)
	}
}

func TestCardDeploysFilterByOwner(t *testing.T) {
	f := newFake()
	// 다른 배포 3개와 lookback 밖 1개는 빠지고, 최근순 5개만 남는다.
	for i := range 6 {
		f.replicaSets = append(f.replicaSets, replicaSet{fmt.Sprintf("demo-shop-%d", i), "demo-shop", fired.Add(-time.Duration(i+2) * time.Hour)})
	}
	f.replicaSets = append(f.replicaSets, replicaSet{"demo-shop-future", "demo-shop", now.Add(time.Hour)})
	c := build(t, f)
	var names []string
	for _, rs := range c.Items.Deploys.ReplicaSets {
		names = append(names, rs.Name)
	}
	if got := strings.Join(names, " "); got != "demo-shop-new demo-shop-0 demo-shop-1 demo-shop-2 demo-shop-3" {
		t.Error(got)
	}
	if p := c.Items.Pods; *p.Total != 2 || *p.Ready != 1 || *p.Restarts != 4 || p.Waiting["ImagePullBackOff"] != 0 {
		t.Error("다른 배포의 파드가 섞임", asJSON(t, p))
	}

	f = newFake()
	f.replicaSets = []replicaSet{{"demo-shop-old", "demo-shop", fired.Add(-48 * time.Hour)}}
	if got := build(t, f).Items.Deploys.Status; got != Empty {
		t.Error(got)
	}
}
