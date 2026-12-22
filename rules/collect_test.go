package rules

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

func collectRule(t *testing.T) Collect {
	t.Helper()
	f, err := os.Open("collect.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := LoadCollect(f)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLoadCollect(t *testing.T) {
	r := collectRule(t)
	if r.ID != "collect-freshness" || r.Bot != "ops-board" || r.Severity != "ticket" || r.MaxRunAge != 3*time.Hour ||
		r.QuietHours != 3 || r.Expected.Hours.From != 9 || r.Expected.Hours.To != 18 || len(r.Version) != 16 {
		t.Errorf("%+v", r)
	}
	valid, err := os.ReadFile("collect.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"schema":          {"collect_rule.v1", "collect_rule.v2"},
		"unknown_field":   {"quiet_hours: 3", "quiet_hours: 3\nextra: 1"},
		"id":              {"id: collect-freshness", "id: X"},
		"bot":             {"bot: ops-board", "bot: ''"},
		"severity":        {"severity: ticket", "severity: high"},
		"age_low":         {"max_run_age: 3h", "max_run_age: 59m"},
		"age_high":        {"max_run_age: 3h", "max_run_age: 49h"},
		"quiet_zero":      {"quiet_hours: 3", "quiet_hours: 0"},
		"quiet_over_span": {"quiet_hours: 3", "quiet_hours: 10"},
		"timezone":        {"timezone: Asia/Seoul", "timezone: Local"},
		"bad_timezone":    {"timezone: Asia/Seoul", "timezone: Asia/Nowhere"},
		"no_days":         {"[mon, tue, wed, thu, fri]", "[]"},
		"duplicate_day":   {"[mon, tue,", "[mon, mon,"},
		"no_from":         {"{from: 9, to: 18}", "{to: 18}"},
		"reversed":        {"{from: 9, to: 18}", "{from: 18, to: 9}"},
	} {
		doc := strings.Replace(string(valid), c[0], c[1], 1)
		if _, err := LoadCollect(strings.NewReader(doc)); doc == string(valid) || !errors.Is(err, ErrBadRule) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// kstAt은 2026-12-<day> <hour>:<min> KST다. 21일은 월요일이다.
func kstAt(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, time.FixedZone("KST", 9*3600)).UTC()
}

// collected는 spans 시각마다 서버 span 하나를 받고 runs 시각에 collect가 성공한 저장소다.
func collected(t *testing.T, spans, runs []time.Time) *sketch.Store {
	t.Helper()
	s, err := sketch.Open(t.Context(), filepath.Join(t.TempDir(), "s.db"), sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	for i, end := range spans {
		doc := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"a"}}]},`+
			`"scopeSpans":[{"spans":[{"traceId":"t","spanId":"%d","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
			`"attributes":[{"key":"http.route","value":{"stringValue":"/x"}},{"key":"http.request.method","value":{"stringValue":"GET"}}]}]}]}]}`+"\n",
			i, end.Add(-time.Millisecond).UnixNano(), end.UnixNano())
		if _, err := s.IngestOTLP(t.Context(), strings.NewReader(doc), end); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range runs {
		if err := s.MarkCollected(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func check(t *testing.T, s *sketch.Store, now time.Time) Freshness {
	t.Helper()
	got, err := CheckCollect(t.Context(), s, collectRule(t), now)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCheckCollect(t *testing.T) {
	cases := map[string]struct {
		now   time.Time
		spans []time.Time
		// run은 마지막 성공이 now보다 앞선 정도다.
		run  time.Duration
		code string
	}{
		"no_spans_in_expected_hours":  {now: kstAt(22, 14, 10), spans: []time.Time{kstAt(22, 9, 30)}, code: CodeNoSpans},
		"spans_in_last_hours":         {now: kstAt(22, 14, 10), spans: []time.Time{kstAt(22, 11, 30)}},
		"night_is_quiet":              {now: kstAt(22, 3, 10)},
		"weekend_is_quiet":            {now: kstAt(20, 14, 10)},
		"window_crosses_opening":      {now: kstAt(22, 11, 10)},
		"all_windows_after_opening":   {now: kstAt(22, 12, 10), code: CodeNoSpans},
		"last_window_at_closing":      {now: kstAt(22, 18, 10), code: CodeNoSpans},
		"window_crosses_closing":      {now: kstAt(22, 19, 10)},
		"open_window_is_not_counted":  {now: kstAt(22, 14, 10), spans: []time.Time{kstAt(22, 14, 5)}, code: CodeNoSpans},
		"run_at_limit":                {now: kstAt(22, 3, 10), run: 3 * time.Hour},
		"run_too_old_even_at_night":   {now: kstAt(22, 3, 10), run: 3*time.Hour + time.Second, code: CodeCollectStopped},
		"run_too_old_wins_over_spans": {now: kstAt(22, 14, 10), run: 4 * time.Hour, code: CodeCollectStopped},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := collected(t, c.spans, []time.Time{c.now.Add(-c.run)})
			if got := check(t, s, c.now); got.Code != c.code {
				t.Errorf("%+v", got)
			}
		})
	}
	t.Run("never_ran", func(t *testing.T) {
		got := check(t, collected(t, nil, nil), kstAt(22, 3, 10))
		if got.Code != CodeCollectStopped || !got.LastRun.IsZero() || got.Runs != 0 {
			t.Errorf("%+v", got)
		}
	})
}

// runs와 received는 now의 UTC 날짜(KST 09:00부터) 안의 값이다.
func TestCheckCollectCountsUTCDay(t *testing.T) {
	now := kstAt(22, 11, 10)
	s := collected(t, []time.Time{kstAt(22, 8, 30), kstAt(22, 9, 30), kstAt(22, 10, 30)},
		[]time.Time{kstAt(22, 8, 40), kstAt(22, 9, 40), kstAt(22, 10, 40)})
	got := check(t, s, now)
	if got.Code != "" || got.Runs != 2 || got.Received != 2 || !got.LastRun.Equal(kstAt(22, 10, 40)) {
		t.Errorf("%+v", got)
	}
}

// 하루가 막 시작하면 quiet_hours개의 창이 전날(UTC)에 있다.
func TestCheckCollectReadsPreviousDay(t *testing.T) {
	rule := collectRule(t)
	rule.Expected.Timezone = "UTC"
	now := time.Date(2026, 12, 22, 0, 10, 0, 0, time.UTC)
	rule.Expected.Hours.From, rule.Expected.Hours.To = 0, 24
	s := collected(t, []time.Time{now.Add(-time.Hour)}, []time.Time{now})
	got, err := CheckCollect(t.Context(), s, rule, now)
	if err != nil || got.Code != "" || got.Received != 0 {
		t.Errorf("%+v %v", got, err)
	}
}
