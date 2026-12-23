package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

// 2026-12-21은 월요일이다. 14일 기간(12-08~12-21)의 업무일은 아래 10일이고 마지막이 판정 날짜다.
const date = "2026-12-21"

var (
	kst      = time.FixedZone("KST", 9*3600)
	workdays = []int{8, 9, 10, 11, 14, 15, 16, 17, 18, 21}
	closed   = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	orders   = sketch.Key{Service: "orders", Method: "GET", Route: "/orders/{id}"}
	// other는 수집이 살아 있음을 보이는 다른 엔드포인트다.
	other = sketch.Key{Service: "health", Method: "GET", Route: "/health"}
)

// load는 12월 day일 현지 hour시에 끝난 요청 n건이다.
type load struct {
	key          sketch.Key
	day, hour, n int
	ms           int
}

func testStore(t *testing.T, cfg sketch.Config, loads ...load) *sketch.Store {
	t.Helper()
	s, err := sketch.Open(t.Context(), filepath.Join(t.TempDir(), "s.db"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	var doc strings.Builder
	id := 0
	for _, l := range loads {
		end := time.Date(2026, 12, l.day, l.hour, 1, 0, 0, kst)
		var spans []string
		for range l.n {
			id++
			spans = append(spans, fmt.Sprintf(`{"traceId":"t","spanId":"%d","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
				`"attributes":[{"key":"http.request.method","value":{"stringValue":%q}},{"key":"http.route","value":{"stringValue":%q}}]}`,
				id, end.Add(-time.Duration(l.ms)*time.Millisecond).UnixNano(), end.UnixNano(), l.key.Method, l.key.Route))
		}
		fmt.Fprintf(&doc, `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":%q}}]},"scopeSpans":[{"spans":[%s]}]}]}`+"\n",
			l.key.Service, strings.Join(spans, ","))
	}
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(doc.String()), closed); err != nil {
		t.Fatal(err)
	}
	return s
}

// daily는 days의 hour시마다 같은 요청을 만든다.
func daily(k sketch.Key, days []int, hour, n, ms int) []load {
	var out []load
	for _, d := range days {
		out = append(out, load{key: k, day: d, hour: hour, n: n, ms: ms})
	}
	return out
}

// testRule은 저장소의 규칙에서 요청 수 하한만 줄인 것이다.
func testRule(t *testing.T) Slow {
	t.Helper()
	text := strings.NewReplacer(
		"min_requests_per_day: 50", "min_requests_per_day: 5",
		"min_requests_per_hour: 10", "min_requests_per_hour: 3",
		"min_requests: 10}", "min_requests: 2}",
	).Replace(ruleText(t))
	r, err := LoadSlow(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func evaluateAt(t *testing.T, s *sketch.Store) Report {
	t.Helper()
	r, err := EvaluateSlow(t.Context(), s, testRule(t), date, closed)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func evaluate(t *testing.T, loads ...[]load) Report {
	t.Helper()
	return evaluateAt(t, testStore(t, sketch.DefaultConfig(), slices.Concat(loads...)...))
}

func endpoint(t *testing.T, r Report, k sketch.Key) Endpoint {
	t.Helper()
	for _, e := range r.Endpoints {
		if e.Key == k {
			return e
		}
	}
	t.Fatalf("%v 없음: %+v", k, r.Endpoints)
	return Endpoint{}
}

func stoppedKeys(r Report) []sketch.Key {
	var out []sketch.Key
	for _, s := range r.Stopped {
		out = append(out, s.Key)
	}
	return out
}

func TestEvaluateSlowDayBoundary(t *testing.T) {
	for name, c := range map[string]struct {
		slow int
		want Verdict
	}{"n_minus_1": {6, NotSatisfied}, "n": {7, Satisfied}} {
		t.Run(name, func(t *testing.T) {
			e := endpoint(t, evaluate(t,
				daily(orders, workdays[:c.slow], 10, 5, 400),
				daily(orders, workdays[c.slow:], 10, 5, 100)), orders)
			if e.Verdict != c.want || e.SlowDays != c.slow || e.UnknownDays != 0 {
				t.Fatalf("endpoint = %+v", e)
			}
			if (e.LevelMS == 300) != (c.want == Satisfied) {
				t.Errorf("level = %v", e.LevelMS)
			}
		})
	}
}

func TestEvaluateIgnoresOutsideBusinessHours(t *testing.T) {
	// 09시와 17시는 안, 08시와 18시는 밖
	e := endpoint(t, evaluate(t,
		daily(orders, workdays, 9, 3, 100), daily(orders, workdays, 17, 3, 100),
		daily(orders, workdays, 8, 10, 2000), daily(orders, workdays, 18, 10, 2000)), orders)
	if e.Verdict != NotSatisfied || e.SlowDays != 0 || e.Days[0].Requests != 6 {
		t.Fatalf("endpoint = %+v", e)
	}
	// slow_hours는 업무 시간 밖의 창도 센다
	if e.SlowHours != 20 {
		t.Errorf("slow_hours = %d", e.SlowHours)
	}
}

func TestEvaluateSkipsWeekend(t *testing.T) {
	e := endpoint(t, evaluate(t,
		daily(orders, workdays[:6], 10, 5, 400), daily(orders, workdays[6:], 10, 5, 100),
		daily(orders, []int{12, 13, 19, 20}, 10, 5, 400)), orders)
	if e.Verdict != NotSatisfied || e.SlowDays != 6 || len(e.Days) != 10 {
		t.Fatalf("endpoint = %+v", e)
	}
}

func TestEvaluateUndecidedWhenDaysUnknown(t *testing.T) {
	slow := daily(orders, workdays[:6], 10, 5, 400)
	rest := workdays[6:]
	cases := map[string]struct {
		loads []load
		cfg   sketch.Config
		state DayState
	}{
		"low_traffic": {daily(orders, rest, 10, 4, 400), sketch.DefaultConfig(), DayLowTraffic},
		"no_requests": {daily(other, rest, 10, 5, 10), sketch.DefaultConfig(), DayNoRequests},
		"no_data":     {nil, sketch.DefaultConfig(), DayNoData},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := endpoint(t, evaluateAt(t, testStore(t, c.cfg, slices.Concat(slow, c.loads)...)), orders)
			if e.Verdict != Undecided || e.SlowDays != 6 || e.UnknownDays != 4 || e.LevelMS != 0 {
				t.Fatalf("endpoint = %+v", e)
			}
			if got := e.Days[6].State; got != c.state {
				t.Errorf("state = %s", got)
			}
		})
	}
}

func TestEvaluateNoDataWhenKeyLimitDropped(t *testing.T) {
	cfg := sketch.DefaultConfig()
	cfg.MaxKeysPerWindow, cfg.MaxKeysPerService = 1, 1
	// 같은 창에서 other가 먼저 자리를 차지해 orders가 버려진다
	e := endpoint(t, evaluateAt(t, testStore(t, cfg,
		load{other, 8, 10, 5, 10}, load{orders, 8, 10, 5, 400}, load{orders, 9, 10, 5, 400})), orders)
	if e.Days[0].State != DayNoData || e.Days[0].Requests != 0 {
		t.Fatalf("day = %+v", e.Days[0])
	}
}

// 상한으로 버린 창이 있어도 요청이 있는 키는 no_data가 아니라 받은 값만으로 판정한다.
func TestEvaluatePartialDayWhenKeyLimitDropped(t *testing.T) {
	cfg := sketch.DefaultConfig()
	cfg.MaxKeysPerWindow, cfg.MaxKeysPerService = 1, 1
	// 8시 창에서는 orders가 버려지고 9시 창의 5건만 남는다
	e := endpoint(t, evaluateAt(t, testStore(t, cfg,
		load{other, 8, 10, 5, 10}, load{orders, 8, 10, 5, 10}, load{orders, 8, 11, 5, 400})), orders)
	if d := e.Days[0]; d.State != DaySlow || d.Requests != 5 {
		t.Fatalf("day = %+v", d)
	}
}

func TestEvaluateZeroRequests(t *testing.T) {
	e := endpoint(t, evaluate(t,
		daily(orders, workdays[:6], 10, 5, 400),
		daily(other, workdays, 10, 5, 10)), orders)
	d := e.Days[9]
	if d.State != DayNoRequests || d.Requests != 0 || e.Verdict != Undecided {
		t.Fatalf("day = %+v, endpoint = %+v", d, e)
	}
	b, err := json.Marshal(d)
	if err != nil || !strings.Contains(string(b), `"p50_ms":null`) {
		t.Errorf("json = %s, %v", b, err)
	}
}

func TestEvaluateUsesMergedP50(t *testing.T) {
	// 시간별 p50 평균은 550ms, 병합 p50은 100ms
	e := endpoint(t, evaluate(t, daily(orders, workdays, 10, 20, 100), daily(orders, workdays, 11, 5, 1000)), orders)
	if e.SlowDays != 0 || e.Verdict != NotSatisfied || e.Days[0].P50MS > 102 {
		t.Fatalf("endpoint = %+v", e)
	}
}

func TestEvaluateHighestLevel(t *testing.T) {
	// 1000ms 이상은 6일뿐이고 500ms 이상은 7일
	e := endpoint(t, evaluate(t,
		daily(orders, workdays[:6], 10, 5, 1200),
		daily(orders, workdays[6:7], 10, 5, 700),
		daily(orders, workdays[7:], 10, 5, 350)), orders)
	if e.Verdict != Satisfied || e.LevelMS != 500 || e.SlowDays != 10 {
		t.Fatalf("endpoint = %+v", e)
	}
}

func TestEvaluateRejectsOpenDay(t *testing.T) {
	s := testStore(t, sketch.DefaultConfig())
	end := time.Date(2026, 12, 21, 18, 0, 0, 0, kst).UTC()
	if _, err := EvaluateSlow(t.Context(), s, testRule(t), date, end.Add(-time.Hour)); !errors.Is(err, ErrDayOpen) {
		t.Fatal(err)
	}
	if _, err := EvaluateSlow(t.Context(), s, testRule(t), date, end); err != nil {
		t.Fatal(err)
	}
}

func TestEvaluateRejectsDate(t *testing.T) {
	s := testStore(t, sketch.DefaultConfig())
	for day, want := range map[string]error{"2026-12-20": ErrNotBusinessDay, "12/21": ErrBadDate} {
		if _, err := EvaluateSlow(t.Context(), s, testRule(t), day, closed); !errors.Is(err, want) {
			t.Errorf("%s: %v", day, err)
		}
	}
	rule := testRule(t)
	rule.Timezone = "Asia/Kolkata"
	if _, err := EvaluateSlow(t.Context(), s, rule, date, closed); !errors.Is(err, sketch.ErrBadRange) {
		t.Errorf("30분 시간대: %v", err)
	}
}

type failingReader struct{ snapshot, merged error }

func (f failingReader) Snapshot(context.Context, time.Time, time.Time) (sketch.Snapshot, error) {
	return sketch.Snapshot{}, f.snapshot
}

func (f failingReader) Merged(context.Context, time.Time, time.Time) ([]sketch.Aggregate, error) {
	return nil, f.merged
}

func TestEvaluateReturnsReadErrors(t *testing.T) {
	boom := errors.New("boom")
	for _, r := range []failingReader{{snapshot: boom}, {merged: boom}} {
		if _, err := EvaluateSlow(t.Context(), r, testRule(t), date, closed); !errors.Is(err, boom) {
			t.Errorf("%+v: %v", r, err)
		}
	}
}

func TestEvaluateLatestDay(t *testing.T) {
	rule := testRule(t)
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, kst).UTC() }
	for _, c := range []struct {
		closed time.Time
		want   string
	}{
		{at(21, 18), "2026-12-21"},
		{at(21, 17), "2026-12-18"},
		{at(20, 23), "2026-12-18"},
		{at(22, 3), "2026-12-21"},
	} {
		if got, err := LatestDay(rule, c.closed); err != nil || got != c.want {
			t.Errorf("%s: %s %v", c.closed, got, err)
		}
	}
	rule.BusinessDays = []string{"mon"}
	if got, err := LatestDay(rule, at(21, 17)); err != nil || got != "2026-12-14" {
		t.Errorf("월요일만: %s %v", got, err)
	}
}

func TestEvaluateOrderAndID(t *testing.T) {
	a := sketch.Key{Service: "a", Method: "POST", Route: "/b"}
	b := sketch.Key{Service: "a", Method: "GET", Route: "/c"}
	r := evaluate(t, []load{{orders, 21, 10, 1, 1}, {a, 21, 10, 1, 1}, {b, 21, 10, 1, 1}})
	var ids []string
	for _, e := range r.Endpoints {
		ids = append(ids, EndpointID(e.Key))
	}
	want := []string{"endpoint:a/GET /c", "endpoint:a/POST /b", "endpoint:orders/GET /orders/{id}"}
	if !slices.Equal(ids, want) {
		t.Errorf("ids = %v", ids)
	}
}

func TestStoppedReportedBelowMinRequests(t *testing.T) {
	// 평소에도 하루 요청이 판정 하한(5) 아래인 엔드포인트가 0건이 됨
	r := evaluate(t, daily(orders, workdays[:5], 16, 2, 10), daily(other, workdays, 16, 2, 10))
	if len(r.Stopped) != 1 {
		t.Fatalf("stopped = %+v", r.Stopped)
	}
	s := r.Stopped[0]
	want := time.Date(2026, 12, 14, 16, 0, 0, 0, kst).UTC()
	if s.Key != orders || s.ActiveDays != 5 || !s.LastRequestHour.Equal(want) {
		t.Fatalf("stopped = %+v", s)
	}
	// 앞선 날이 min_active_days에 못 미치면 내지 않는다
	r = evaluate(t, daily(orders, workdays[:4], 16, 2, 10), daily(other, workdays, 16, 2, 10))
	if len(r.Stopped) != 0 {
		t.Errorf("4일: %+v", r.Stopped)
	}
}

func TestStoppedIgnoresMorningOnlyEndpoint(t *testing.T) {
	r := evaluate(t, daily(orders, workdays[:9], 10, 5, 10), daily(other, workdays, 16, 2, 10))
	if got := stoppedKeys(r); len(got) != 0 {
		t.Fatalf("stopped = %v", got)
	}
}

func TestStoppedSkipsKeyLimitedHours(t *testing.T) {
	cfg := sketch.DefaultConfig()
	cfg.MaxKeysPerWindow, cfg.MaxKeysPerService = 1, 1
	loads := daily(orders, workdays[:9], 16, 2, 10)
	loads = append(loads, load{other, 21, 16, 2, 10}, load{orders, 21, 16, 2, 10})
	r := evaluateAt(t, testStore(t, cfg, loads...))
	if len(r.Stopped) != 0 || len(r.KeyLimitHours) != 1 || !r.Collected {
		t.Fatalf("report = %+v", r)
	}
}

func TestEvaluateNoCollection(t *testing.T) {
	// 마지막 3시간(15~18시)에 받은 span이 없음. 18시 뒤의 자료는 그 시간대를 채우지 않는다
	r := evaluate(t, daily(orders, workdays, 16, 2, 10)[:9], []load{{orders, 21, 10, 5, 10}, {other, 21, 19, 5, 10}})
	if r.Collected || len(r.Stopped) != 0 || len(r.EmptyHours) != 8 {
		t.Fatalf("report = %+v", r)
	}
}

// 판정 날짜의 자정 전에 닫힌 시각이 있으면 그 뒤의 창은 slow_hours에 세지 않는다.
func TestEvaluateSkipsOpenWindows(t *testing.T) {
	s := testStore(t, sketch.DefaultConfig(), append(daily(orders, workdays, 10, 5, 400), load{orders, 21, 20, 5, 400})...)
	for name, c := range map[string]struct {
		closed time.Time
		want   int
	}{"at_close": {time.Date(2026, 12, 21, 18, 0, 0, 0, kst), 10}, "after_midnight": {closed, 11}} {
		r, err := EvaluateSlow(t.Context(), s, testRule(t), date, c.closed)
		if err != nil {
			t.Fatal(err)
		}
		if got := endpoint(t, r, orders).SlowHours; got != c.want {
			t.Errorf("%s: slow_hours = %d, 기대 %d", name, got, c.want)
		}
	}
}
