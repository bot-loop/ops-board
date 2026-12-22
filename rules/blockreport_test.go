package rules

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const blockReportYAML = `schema: ops-board.block_report_rule.v1
id: block-weekly
timezone: Asia/Seoul
expiry_grace: 15m
`

func TestLoadBlockReportFile(t *testing.T) {
	f, err := os.Open("block-report.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := LoadBlockReport(f)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != "block-weekly" || r.Timezone != "Asia/Seoul" || r.ExpiryGrace != 15*time.Minute || len(r.Version) != 16 {
		t.Fatalf("%+v", r)
	}
}

func TestLoadBlockReportRejects(t *testing.T) {
	for name, edit := range map[string][2]string{
		"schema":           {"block_report_rule.v1", "block_report_rule.v2"},
		"id":               {"block-weekly", "Block Weekly"},
		"unknown_field":    {"id:", "extra: 1\nid:"},
		"empty_timezone":   {"Asia/Seoul", `""`},
		"local_timezone":   {"Asia/Seoul", "Local"},
		"bad_timezone":     {"Asia/Seoul", "Asia/Nowhere"},
		"no_grace":         {"expiry_grace: 15m\n", ""},
		"null_grace":       {"15m", "null"},
		"negative_grace":   {"15m", "-1s"},
		"grace_over_a_day": {"15m", "24h1s"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadBlockReport(strings.NewReader(strings.Replace(blockReportYAML, edit[0], edit[1], 1)))
			if !errors.Is(err, ErrBadRule) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestBlockReportWeek(t *testing.T) {
	r := BlockReport{Timezone: "Asia/Seoul"}
	end := time.Date(2027, 1, 3, 15, 0, 0, 0, time.UTC)
	from, to, err := r.Week("2026-W53", end)
	if err != nil || !from.Equal(time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)) || !to.Equal(end) {
		t.Fatalf("from = %s, to = %s, err = %v", from, to, err)
	}
	if _, _, err := r.Week("2026-W53", end.Add(-time.Second)); !errors.Is(err, ErrWeekOpen) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := r.Week("2027-W53", end); !errors.Is(err, ErrBadWeek) {
		t.Fatalf("err = %v", err)
	}
}
