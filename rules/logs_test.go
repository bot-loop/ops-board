package rules

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func logRuleText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("logs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLoadLogs(t *testing.T) {
	l, err := LoadLogs(strings.NewReader(logRuleText(t)))
	if err != nil {
		t.Fatal(err)
	}
	if l.ID != "silent-error" || l.MaxNewPerWeek != 5 || len(l.Version) != 16 ||
		l.Sources[0] != (LogSource{Service: "demo-shop", Repo: "bot-loop/ops-board"}) {
		t.Fatalf("%+v", l)
	}
}

func TestLoadLogsRejects(t *testing.T) {
	good := logRuleText(t)
	for name, c := range map[string]struct{ old, new string }{
		"limit_six":         {"max_new_per_week: 5", "max_new_per_week: 6"},
		"limit_zero":        {"max_new_per_week: 5", "max_new_per_week: 0"},
		"unknown_field":     {"min_days: 2", "min_days: 2\nextra: 1"},
		"schema":            {"log_rule.v1", "log_rule.v2"},
		"id":                {"id: silent-error", "id: X"},
		"timezone":          {"Asia/Seoul", "Local"},
		"min_count":         {"min_count: 5", "min_count: 0"},
		"min_days":          {"min_days: 2", "min_days: 8"},
		"max_templates":     {"max_templates: 10000", "max_templates: 0"},
		"repo":              {"repo: bot-loop/ops-board", "repo: /tmp/x/y"},
		"duplicate_service": {"sources:\n", "sources:\n  - {service: demo-shop, repo: a/b}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(good, c.old, c.new, 1)
			if _, err := LoadLogs(strings.NewReader(text)); text == good || !errors.Is(err, ErrBadRule) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestLogsWeek(t *testing.T) {
	l := Logs{Timezone: "Asia/Seoul"}
	later := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for week, monday := range map[string]string{"2026-W51": "2026-12-14", "2026-W53": "2026-12-28", "2027-W01": "2027-01-04"} {
		from, to, err := l.Week(week, later)
		if err != nil || from.Format(time.DateOnly) != monday || to.Sub(from) != 7*24*time.Hour || from.UTC().Hour() != 15 {
			t.Errorf("%s: %v %v %v", week, from, to, err)
		}
	}
	for _, week := range []string{"", "2026-51", "2026-W00", "2025-W53", "2026-W54", "2026-W5"} {
		if _, _, err := l.Week(week, later); !errors.Is(err, ErrBadWeek) {
			t.Errorf("%q: %v", week, err)
		}
	}
	// W51은 2026-12-20 15:00 UTC에 닫힌다.
	end := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	if _, _, err := l.Week("2026-W51", end); err != nil {
		t.Error(err)
	}
	if _, _, err := l.Week("2026-W51", end.Add(-time.Second)); !errors.Is(err, ErrWeekOpen) {
		t.Error(err)
	}
}
