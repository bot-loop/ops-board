package rules

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func ruleText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("slow.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLoadSlowRepoFile(t *testing.T) {
	r, err := LoadSlow(strings.NewReader(ruleText(t)))
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != "slow-p50" || r.BusinessHours.From != 9 || r.BusinessHours.To != 18 || len(r.LevelsMS) != 3 || r.LevelsMS[0] != 300 ||
		r.LookbackDays != 14 || r.MinSlowDays != 7 || r.Stopped.QuietHours != 3 ||
		r.Evidence.MaxCandidates != 20 || r.Evidence.SampleTraces != 3 || r.Evidence.TopSpans != 5 || r.Evidence.SequentialMinCalls != 5 {
		t.Fatalf("rule = %+v", r)
	}
	if len(r.Version) != 16 || strings.ToLower(r.Version) != r.Version {
		t.Errorf("version = %q", r.Version)
	}
	changed, err := LoadSlow(strings.NewReader(ruleText(t) + "# 주석\n"))
	if err != nil || changed.Version == r.Version {
		t.Errorf("바이트가 바뀌었는데 version이 같음: %v %q", err, changed.Version)
	}
}

func TestLoadSlowRejects(t *testing.T) {
	cases := map[string]struct{ old, new, field string }{
		"unknown_field":             {"min_slow_days: 7", "min_slow_days: 7\nmin_slow_day: 1", "min_slow_day"},
		"min_slow_days_unreachable": {"min_slow_days: 7", "min_slow_days: 11", "min_slow_days"},
		"min_slow_days_zero":        {"min_slow_days: 7", "min_slow_days: 0", "min_slow_days"},
		"schema":                    {"slow_rule.v1", "slow_rule.v2", "schema"},
		"id":                        {"id: slow-p50", "id: Slow", "id"},
		"timezone":                  {"Asia/Seoul", "Asia/Nowhere", "timezone"},
		"timezone_local":            {"Asia/Seoul", "Local", "timezone"},
		"weekday":                   {"thu, fri]", "thu, funday]", "business_days"},
		"weekday_twice":             {"thu, fri]", "thu, thu]", "business_days"},
		"no_weekday":                {"[mon, tue, wed, thu, fri]", "[]", "business_days"},
		"hours_reversed":            {"from: 9, to: 18", "from: 18, to: 9", "business_hours"},
		"hours_no_from":             {"from: 9, to: 18", "to: 18", "business_hours"},
		"hours_past_24":             {"to: 18", "to: 25", "business_hours"},
		"levels_order":              {"[300, 500, 1000]", "[500, 300]", "levels_ms"},
		"levels_zero":               {"[300, 500, 1000]", "[0, 300]", "levels_ms"},
		"levels_nan":                {"[300, 500, 1000]", "[.nan]", "levels_ms"},
		"levels_inf":                {"[300, 500, 1000]", "[.inf]", "levels_ms"},
		"levels_six":                {"[300, 500, 1000]", "[1, 2, 3, 4, 5, 6]", "levels_ms"},
		"lookback":                  {"lookback_days: 14", "lookback_days: 29", "lookback_days"},
		"per_day":                   {"min_requests_per_day: 50", "min_requests_per_day: 0", "min_requests_per_day"},
		"per_hour":                  {"min_requests_per_hour: 10", "min_requests_per_hour: 0", "min_requests_per_hour"},
		"quiet_hours":               {"quiet_hours: 3", "quiet_hours: 10", "quiet_hours"},
		"active_days":               {"min_active_days: 5", "min_active_days: 0", "min_active_days"},
		"stopped_requests":          {"min_requests: 10}", "min_requests: 0}", "stopped.min_requests"},
		"max_candidates_zero":       {"max_candidates: 20", "max_candidates: 0", "evidence.max_candidates"},
		"max_candidates_over":       {"max_candidates: 20", "max_candidates: 101", "evidence.max_candidates"},
		"sample_traces":             {"sample_traces: 3", "sample_traces: 11", "evidence.sample_traces"},
		"top_spans":                 {"top_spans: 5", "top_spans: 21", "evidence.top_spans"},
		"sequential_min_calls":      {"sequential_min_calls: 5", "sequential_min_calls: 1", "evidence.sequential_min_calls"},
		"second_document":           {"schema:", "a: 1\n---\nschema:", ""},
	}
	base := ruleText(t)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(base, c.old, c.new, 1)
			if text == base {
				t.Fatalf("바꿀 곳이 없음: %q", c.old)
			}
			_, err := LoadSlow(strings.NewReader(text))
			if !errors.Is(err, ErrBadRule) || !strings.Contains(err.Error(), c.field) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestBusinessRange(t *testing.T) {
	r, err := LoadSlow(strings.NewReader(ruleText(t)))
	if err != nil {
		t.Fatal(err)
	}
	from, to, err := r.BusinessRange("2026-12-21")
	if err != nil || from.Format(time.RFC3339) != "2026-12-21T00:00:00Z" || to.Format(time.RFC3339) != "2026-12-21T09:00:00Z" {
		t.Fatalf("%v %v %v", from, to, err)
	}
	if _, _, err := r.BusinessRange("latest"); !errors.Is(err, ErrBadDate) {
		t.Fatalf("err = %v", err)
	}
}
