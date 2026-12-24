package rules

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

const reportText = `schema: ops-board.report_rule.v1
id: weekly-report
timezone: Asia/Seoul
compare_days: 14
min_requests: 200
`

func TestLoadWeeklyRepoFile(t *testing.T) {
	f, err := os.Open("report.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	w, err := LoadWeekly(f)
	if err != nil {
		t.Fatal(err)
	}
	if w.ConversionLagWeeks != 2 || w.CompareDays != 14 || w.IssueBaseline.Days != 14 || w.MinRequests != 200 || len(w.Version) != 16 {
		t.Fatalf("%+v", w)
	}
}

func TestLoadWeeklyDefaultsAndBounds(t *testing.T) {
	load := func(extra string) (Weekly, error) { return LoadWeekly(strings.NewReader(reportText + extra)) }
	w, err := load("")
	if err != nil || w.ConversionLagWeeks != 2 || w.IssueBaseline.Days != 14 {
		t.Fatalf("%+v %v", w, err)
	}
	for _, extra := range []string{"conversion_lag_weeks: 0\n", "conversion_lag_weeks: 12\n",
		"issue_baseline: {days: 1}\n", "issue_baseline: {days: 90}\n"} {
		if _, err := load(extra); err != nil {
			t.Errorf("%s: %v", extra, err)
		}
	}
	for _, extra := range []string{"conversion_lag_weeks: -1\n", "conversion_lag_weeks: 13\n",
		"issue_baseline: {days: 0}\n", "issue_baseline: {days: 91}\n", "unknown: 1\n"} {
		if _, err := load(extra); !errors.Is(err, ErrBadRule) {
			t.Errorf("%s: %v", extra, err)
		}
	}
	for old, new := range map[string]string{
		"report_rule.v1":    "report_rule.v2",
		"id: weekly-report": "id: W",
		"Asia/Seoul":        "Local",
		"compare_days: 14":  "compare_days: 15",
		"min_requests: 200": "min_requests: 0",
	} {
		if _, err := LoadWeekly(strings.NewReader(strings.Replace(reportText, old, new, 1))); !errors.Is(err, ErrBadRule) {
			t.Errorf("%s: %v", new, err)
		}
	}
}

// 집계 창이 UTC 정시 단위라 오프셋에 분이 있는 시간대는 받지 않는다. 일 년 중 일부만 그런 곳도 같다.
func TestLoadWeeklyRejectsPartialHourZone(t *testing.T) {
	load := func(zone string) (Weekly, error) {
		return LoadWeekly(strings.NewReader(strings.Replace(reportText, "Asia/Seoul", zone, 1)))
	}
	for _, zone := range []string{"Asia/Kolkata", "Asia/Kathmandu", "Australia/Lord_Howe"} {
		if _, err := load(zone); !errors.Is(err, ErrBadRule) {
			t.Errorf("%s: %v", zone, err)
		}
	}
	for _, zone := range []string{"UTC", "America/New_York"} {
		if _, err := load(zone); err != nil {
			t.Errorf("%s: %v", zone, err)
		}
	}
}

// 빈 이름은 time.LoadLocation이 UTC로 읽으므로 따로 거부한다.
func TestLoadWeeklyRejectsUnknownZone(t *testing.T) {
	for _, zone := range []string{"Asia/Nowhere", `""`} {
		_, err := LoadWeekly(strings.NewReader(strings.Replace(reportText, "Asia/Seoul", zone, 1)))
		if !errors.Is(err, ErrBadRule) || !strings.Contains(err.Error(), "timezone") {
			t.Errorf("%s: %v", zone, err)
		}
	}
}

func TestSlowCheckWholeHourZone(t *testing.T) {
	rule := testRule(t)
	if err := rule.CheckWholeHourZone(); err != nil {
		t.Error(err)
	}
	for _, zone := range []string{"Asia/Kolkata", "Asia/Nowhere"} {
		rule.Timezone = zone
		if err := rule.CheckWholeHourZone(); !errors.Is(err, ErrBadRule) {
			t.Errorf("%s: %v", zone, err)
		}
	}
}

func TestWeeklyWeek(t *testing.T) {
	w, err := LoadWeekly(strings.NewReader(reportText))
	if err != nil {
		t.Fatal(err)
	}
	from, to, err := w.Week("2026-W51", closed)
	if err != nil || from.Format(time.RFC3339) != "2026-12-14T00:00:00+09:00" || to.Format(time.RFC3339) != "2026-12-21T00:00:00+09:00" {
		t.Fatal(from, to, err)
	}
	if _, _, err := w.Week("2026-W52", closed); !errors.Is(err, ErrWeekOpen) {
		t.Fatal(err)
	}
}

func TestBusinessRanges(t *testing.T) {
	rule := testRule(t)
	local := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, kst) }
	span := func(day, from, to int) sketch.Range {
		return sketch.Range{From: local(day, from, 0).UTC(), To: local(day, to, 0).UTC()}
	}
	for name, c := range map[string]struct {
		from, to time.Time
		want     []sketch.Range
	}{
		// 12-18은 금요일, 19~20은 주말이다. 끝이 걸친 시간은 뺀다.
		"over_weekend": {local(18, 10, 30), local(21, 11, 30), []sketch.Range{span(18, 11, 18), span(21, 9, 11)}},
		"night":        {local(14, 20, 0), local(15, 8, 0), nil},
		"weekend":      {local(19, 0, 0), local(21, 0, 0), nil},
		"one_hour":     {local(14, 9, 0), local(14, 10, 0), []sketch.Range{span(14, 9, 10)}},
	} {
		got, err := rule.BusinessRanges(c.from, c.to)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}
