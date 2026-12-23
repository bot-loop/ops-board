package rules

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/metrics"
)

func burnRule(t *testing.T) Burn {
	t.Helper()
	f, err := os.Open("burn.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := LoadBurn(f)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// fakeMetrics는 식마다 값 하나를 돌려준다. 없는 식은 빈 결과다.
type fakeMetrics struct {
	values map[string]float64
	exprs  []string
	at     []time.Time
}

// Range는 metrics.Querier를 만족시키기 위한 것이다. 번레이트 판정은 범위 조회를 쓰지 않는다.
func (f *fakeMetrics) Range(context.Context, string, time.Time, time.Time, time.Duration) ([]metrics.Series, error) {
	return nil, errors.New("범위 조회는 쓰지 않음")
}

func (f *fakeMetrics) Instant(_ context.Context, expr string, at time.Time) ([]metrics.Series, error) {
	f.exprs, f.at = append(f.exprs, expr), append(f.at, at)
	v, ok := f.values[expr]
	if !ok {
		return nil, nil
	}
	return []metrics.Series{{Points: []metrics.Point{{At: at, Value: v}}}}, nil
}

var burnWindows = []time.Duration{5 * time.Minute, 30 * time.Minute, time.Hour, 6 * time.Hour, 72 * time.Hour}

// traffic은 창마다 전체 1000건과 나쁜 비율 ratio를 채운다. ratio가 없는 창은 0이다.
func traffic(slo SLO, ratio map[time.Duration]float64) *fakeMetrics {
	f := &fakeMetrics{values: map[string]float64{}}
	for _, w := range burnWindows {
		f.set(slo, w, 1000, 1000*ratio[w])
	}
	return f
}

// set은 창 하나의 전체 요청 수와 나쁜 요청 수다.
func (f *fakeMetrics) set(slo SLO, w time.Duration, total, bad float64) {
	f.values[metrics.Increase(slo.Total, w)] = total
	if slo.Good != nil {
		f.values[metrics.Increase(*slo.Good, w)] = total - bad
		return
	}
	f.values[metrics.Increase(*slo.Errors, w)] = bad
}

// drop은 창 하나의 전체 요청과 good/errors 시계열을 지운다.
func (f *fakeMetrics) drop(slo SLO, w time.Duration) {
	delete(f.values, metrics.Increase(slo.Total, w))
	if slo.Good != nil {
		delete(f.values, metrics.Increase(*slo.Good, w))
		return
	}
	delete(f.values, metrics.Increase(*slo.Errors, w))
}

func lastWeek(rule Burn, slo SLO) string {
	return metrics.IncreaseOffset(slo.Total, rule.Stopped.Window, rule.Stopped.CompareOffset)
}

func TestEvaluateBurn(t *testing.T) {
	rule := burnRule(t)
	slo, errorSLO := rule.SLOs[0], rule.SLOs[1]
	const m, h = time.Minute, time.Hour
	// 99% 목표에서 14.4배는 나쁜 비율 0.144, 6배는 0.06, 1배는 0.01을 넘는 것이다.
	all := func(r float64) map[time.Duration]float64 {
		out := map[time.Duration]float64{}
		for _, w := range burnWindows {
			out[w] = r
		}
		return out
	}
	for name, c := range map[string]struct {
		slo     SLO
		fake    func() *fakeMetrics
		verdict BurnVerdict
		code    string
		states  []string
	}{
		"quiet": {slo, func() *fakeMetrics { return traffic(slo, nil) }, BurnOK, "",
			[]string{"within", "within", "within"}},
		// 6시간 창은 6h/30m의 긴 창이면서 72h/6h의 짧은 창이라 긴 창만 넘는 경우를 둘로 나눈다.
		"long_only": {slo, func() *fakeMetrics { return traffic(slo, map[time.Duration]float64{h: 0.5, 6 * h: 0.5}) },
			BurnOK, "", []string{"within", "within", "within"}},
		"ticket_long_only": {slo, func() *fakeMetrics { return traffic(slo, map[time.Duration]float64{72 * h: 0.5}) },
			BurnOK, "", []string{"within", "within", "within"}},
		"short_only": {slo, func() *fakeMetrics {
			return traffic(slo, map[time.Duration]float64{5 * m: 0.5, 30 * m: 0.5, 6 * h: 0.02})
		},
			BurnOK, "", []string{"within", "within", "within"}},
		"both_page": {slo, func() *fakeMetrics { return traffic(slo, map[time.Duration]float64{5 * m: 0.2, h: 0.2}) },
			BurnPage, "burn_1h_5m", []string{"exceeded", "within", "within"}},
		"second_pair": {slo, func() *fakeMetrics { return traffic(slo, map[time.Duration]float64{30 * m: 0.07, 6 * h: 0.07}) },
			BurnPage, "burn_6h_30m", []string{"within", "exceeded", "within"}},
		"both_ticket": {slo, func() *fakeMetrics { return traffic(slo, map[time.Duration]float64{6 * h: 0.02, 72 * h: 0.02}) },
			BurnTicket, "burn_72h_6h", []string{"within", "within", "exceeded"}},
		"page_hides_ticket": {slo, func() *fakeMetrics { return traffic(slo, all(0.5)) },
			BurnPage, "burn_1h_5m", []string{"exceeded", "exceeded", "exceeded"}},
		"stopped_zero": {slo, func() *fakeMetrics {
			f := traffic(slo, nil)
			f.set(slo, h, 0, 0)
			f.set(slo, 5*m, 0, 0)
			f.values[lastWeek(rule, slo)] = 100
			return f
		}, BurnStopped, "stopped", []string{"low_traffic", "within", "within"}},
		"stopped_series_gone": {slo, func() *fakeMetrics {
			return &fakeMetrics{values: map[string]float64{lastWeek(rule, slo): 5000}}
		}, BurnStopped, "stopped", []string{"low_traffic", "low_traffic", "low_traffic"}},
		"stopped_over_ticket": {slo, func() *fakeMetrics {
			f := traffic(slo, map[time.Duration]float64{6 * h: 0.02, 72 * h: 0.02})
			f.drop(slo, h)
			f.values[lastWeek(rule, slo)] = 5000
			return f
		}, BurnStopped, "stopped", nil},
		"idle_last_week_too": {slo, func() *fakeMetrics {
			f := traffic(slo, nil)
			for _, w := range burnWindows {
				f.set(slo, w, 0, 0)
			}
			f.values[lastWeek(rule, slo)] = 99
			return f
		}, BurnLowTraffic, "", []string{"low_traffic", "low_traffic", "low_traffic"}},
		"low_traffic": {slo, func() *fakeMetrics {
			f := traffic(slo, nil)
			f.set(slo, h, 99, 99)
			f.set(slo, 5*m, 9, 9)
			return f
		}, BurnLowTraffic, "", []string{"low_traffic", "within", "within"}},
		"min_requests_is_enough": {slo, func() *fakeMetrics {
			f := traffic(slo, nil)
			f.set(slo, h, 100, 100)
			f.set(slo, 5*m, 1, 1) // 짧은 창에는 하한이 없다
			return f
		}, BurnPage, "burn_1h_5m", []string{"exceeded", "within", "within"}},
		"no_error_series": {errorSLO, func() *fakeMetrics {
			f := traffic(errorSLO, nil)
			for _, w := range burnWindows {
				delete(f.values, metrics.Increase(*errorSLO.Errors, w))
			}
			return f
		}, BurnOK, "", []string{"within", "within", "within"}},
		"errors_counted": {errorSLO, func() *fakeMetrics { return traffic(errorSLO, all(0.02)) },
			BurnTicket, "burn_72h_6h", []string{"within", "within", "exceeded"}},
		"good_series_missing": {slo, func() *fakeMetrics {
			f := traffic(slo, nil)
			for _, w := range burnWindows {
				delete(f.values, metrics.Increase(*slo.Good, w))
			}
			return f
		}, BurnNoData, "", []string{"no_data", "no_data", "no_data"}},
		"good_missing_in_short_window": {slo, func() *fakeMetrics {
			f := traffic(slo, nil)
			delete(f.values, metrics.Increase(*slo.Good, 5*m))
			return f
		}, BurnNoData, "", []string{"no_data", "within", "within"}},
		"good_over_total": {slo, func() *fakeMetrics { return traffic(slo, all(-0.01)) },
			BurnOK, "", []string{"within", "within", "within"}},
		"nothing": {slo, func() *fakeMetrics { return &fakeMetrics{} }, BurnNoData, "",
			[]string{"low_traffic", "low_traffic", "low_traffic"}},
	} {
		t.Run(name, func(t *testing.T) {
			one := rule
			one.SLOs = []SLO{c.slo}
			got, err := EvaluateBurn(t.Context(), c.fake(), one, time.Unix(1_800_000_000, 0))
			if err != nil || len(got) != 1 {
				t.Fatal(got, err)
			}
			var states []string
			for _, w := range got[0].Windows {
				states = append(states, w.State)
				if w.LongBad != nil && *w.LongBad < 0 {
					t.Errorf("long_bad = %d", *w.LongBad)
				}
			}
			if got[0].Verdict != c.verdict || got[0].Code != c.code || (c.states != nil && !slices.Equal(states, c.states)) {
				t.Errorf("%s %q %v", got[0].Verdict, got[0].Code, states)
			}
		})
	}

	// 0.5 목표의 1.5배는 나쁜 비율 0.75로 부동소수점 오차 없이 경계에 선다.
	// 한쪽 창만 경계에 두어 긴 창과 짧은 창의 비교를 따로 확인한다.
	for name, c := range map[string]struct{ long, short, longBurn, shortBurn float64 }{
		"equal_is_within":       {0.75, 0.75, 1.5, 1.5},
		"equal_long_is_within":  {0.75, 0.9, 1.5, 1.8},
		"equal_short_is_within": {0.9, 0.75, 1.8, 1.5},
	} {
		t.Run(name, func(t *testing.T) {
			one := rule
			one.Windows = []BurnWindow{{Long: h, Short: 5 * m, Factor: 1.5, Severity: "page"}}
			s := slo
			s.Objective = 0.5
			one.SLOs = []SLO{s}
			f := traffic(s, map[time.Duration]float64{h: c.long, 5 * m: c.short})
			got, err := EvaluateBurn(t.Context(), f, one, time.Unix(0, 0))
			if err != nil || got[0].Verdict != BurnOK ||
				*got[0].Windows[0].LongBurn != c.longBurn || *got[0].Windows[0].ShortBurn != c.shortBurn {
				t.Fatal(got, err)
			}
		})
	}
}

// twoSeries는 모든 조회에 시계열 2개를 낸다.
type twoSeries struct{ fakeMetrics }

func (*twoSeries) Instant(_ context.Context, _ string, at time.Time) ([]metrics.Series, error) {
	one := metrics.Series{Points: []metrics.Point{{At: at, Value: 1000}}}
	return []metrics.Series{one, one}, nil
}

// sum(...)이 시계열을 여러 개 내면 첫 값으로 판정하지 않는다.
func TestEvaluateBurnRejectsManySeries(t *testing.T) {
	got, err := EvaluateBurn(t.Context(), &twoSeries{}, burnRule(t), time.Unix(0, 0))
	if err == nil || got != nil || !strings.Contains(err.Error(), "시계열 2개") {
		t.Fatal(got, err)
	}
}

func TestEvaluateBurnQueries(t *testing.T) {
	rule := burnRule(t)
	rule.SLOs = rule.SLOs[:1]
	f := traffic(rule.SLOs[0], nil)
	f.set(rule.SLOs[0], time.Hour, 1303.4, 325.6)
	now := time.Unix(1_800_000_000, 0)
	got, err := EvaluateBurn(t.Context(), f, rule, now)
	if err != nil {
		t.Fatal(err)
	}
	w := got[0].Windows[0]
	if w.Long != "1h0m0s" || w.Short != "5m0s" || w.LongRequests != 1303 || *w.LongBad != 326 {
		t.Errorf("%+v", w)
	}
	// 창 5개에 2번씩과 지난주 비교 1번. 모두 같은 시각이다.
	unique := slices.Compact(slices.Sorted(slices.Values(f.exprs)))
	if len(f.exprs) != 11 || len(unique) != 11 || slices.ContainsFunc(f.at, func(at time.Time) bool { return !at.Equal(now) }) {
		t.Errorf("%d %v", len(f.exprs), f.exprs)
	}
}

func TestLoadBurnRepoFile(t *testing.T) {
	r := burnRule(t)
	want := []BurnWindow{
		{Long: time.Hour, Short: 5 * time.Minute, Factor: 14.4, Severity: "page"},
		{Long: 6 * time.Hour, Short: 30 * time.Minute, Factor: 6, Severity: "page"},
		{Long: 72 * time.Hour, Short: 6 * time.Hour, Factor: 1, Severity: "ticket"},
	}
	if r.ID != "slo-burn" || len(r.Version) != 16 || r.Period != 720*time.Hour || !slices.Equal(r.Windows, want) ||
		r.MinRequests != 100 || r.Stopped.Window != time.Hour || r.Stopped.CompareOffset != 168*time.Hour {
		t.Errorf("%+v", r)
	}
	if len(r.SLOs) != 2 || r.SLOs[0].ID != "demo-shop-latency" || r.SLOs[0].Objective != 0.99 ||
		r.SLOs[0].Good == nil || r.SLOs[0].Good.Labels["le"] != "1000.0" || r.SLOs[0].Errors != nil ||
		r.SLOs[1].ID != "demo-shop-errors" || r.SLOs[1].Errors == nil || r.SLOs[1].Good != nil {
		t.Errorf("%+v", r.SLOs)
	}
}

func TestLoadBurnRejects(t *testing.T) {
	valid, err := os.ReadFile("burn.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"schema":             {"burn_rule.v1", "burn_rule.v2"},
		"unknown_field":      {"min_requests: 100", "min_requests: 100\nextra: 1"},
		"id":                 {"id: slo-burn", "id: X"},
		"factor_unreachable": {"objective: 0.99", "objective: 0.9"},
		"factor_exactly_all": {"factor: 14.4", "factor: 100"},
		"factor_zero":        {"factor: 6,", "factor: 0,"},
		"severity":           {"severity: ticket", "severity: high"},
		"short_not_shorter":  {"short: 5m", "short: 1h"},
		"long_over_period":   {"period: 720h", "period: 48h"},
		"fraction_second":    {"short: 5m", "short: 1500ms"},
		"repeated_pair":      {"{long: 6h, short: 30m,", "{long: 1h, short: 5m,"},
		"objective_one":      {"objective: 0.99", "objective: 1"},
		"objective_zero":     {"objective: 0.99", "objective: 0"},
		"min_requests":       {"min_requests: 100", "min_requests: 0"},
		"stopped_window":     {"window: 1h,", "window: 0s,"},
		"duplicate_slo":      {"id: demo-shop-errors", "id: demo-shop-latency"},
		"slo_id":             {"id: demo-shop-errors", "id: Demo"},
		"service":            {"service: demo-shop\n", "service: ''\n"},
		"metric_name":        {"metric: traces_span_metrics_calls_total", "metric: 'up) or vector(1'"},
		"label_name":         {"span_kind: SPAN_KIND_SERVER", "'span-kind': SPAN_KIND_SERVER"},
		"empty_label":        {"le: \"1000.0\"", "le: \"\""},
		"no_total_labels":    {"total: {metric: traces_span_metrics_calls_total, labels: {service_name: demo-shop, span_kind: SPAN_KIND_SERVER}}", "total: {metric: traces_span_metrics_calls_total}"},
		"both_good_errors":   {"    errors:", "    good: {metric: m}\n    errors:"},
		"neither":            {"    errors: {metric: traces_span_metrics_calls_total, labels: {service_name: demo-shop, span_kind: SPAN_KIND_SERVER, status_code: STATUS_CODE_ERROR}}\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			doc := strings.Replace(string(valid), c[0], c[1], 1)
			if _, err := LoadBurn(strings.NewReader(doc)); doc == string(valid) || !errors.Is(err, ErrBadRule) {
				t.Errorf("%v", err)
			}
		})
	}
	for name, doc := range map[string]string{
		"no_windows": "schema: ops-board.burn_rule.v1\nid: slo-burn\n",
		"no_slos": "schema: ops-board.burn_rule.v1\nid: slo-burn\nperiod: 720h\nwindows: [{long: 1h, short: 5m, factor: 1, severity: page}]\n" +
			"min_requests: 1\nstopped: {window: 1h, compare_offset: 1h}\n",
	} {
		if _, err := LoadBurn(strings.NewReader(doc)); !errors.Is(err, ErrBadRule) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
