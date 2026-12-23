package rules

// 주간 보고 규칙이다. 계약은 docs/design/v0.2.md의 #13 절에 있다.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/bot-loop/ops-board/sketch"
)

const (
	reportSchema = "ops-board.report_rule.v1"

	maxConversionLagWeeks = 12
	// maxCompareDays는 앞뒤 구간을 sketch 보관 기간(35일) 안에서 읽는 값이다.
	maxCompareDays  = 14
	maxBaselineDays = 90

	defaultConversionLagWeeks = 2
	defaultBaselineDays       = 14
)

// Weekly는 주간 보고 규칙이다. LoadWeekly로만 만든다.
type Weekly struct {
	ID                 string `yaml:"id"`
	Version            string `yaml:"-"` // 파일 바이트의 SHA-256 앞 16자
	Timezone           string `yaml:"timezone"`
	ConversionLagWeeks int    `yaml:"conversion_lag_weeks"`
	CompareDays        int    `yaml:"compare_days"` // 이슈가 닫힌 뒤 구간
	IssueBaseline      struct {
		Days int `yaml:"days"` // 이슈가 생기기 전 구간
	} `yaml:"issue_baseline"`
	MinRequests int64 `yaml:"min_requests"`
}

type weeklyFile struct {
	Schema string `yaml:"schema"`
	Weekly `yaml:",inline"`
}

// LoadWeekly는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
// conversion_lag_weeks와 issue_baseline.days는 빠지면 기본값이다.
func LoadWeekly(r io.Reader) (Weekly, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Weekly{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f weeklyFile
	f.ConversionLagWeeks, f.IssueBaseline.Days = defaultConversionLagWeeks, defaultBaselineDays
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Weekly{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != reportSchema {
		return Weekly{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return Weekly{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.Weekly, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (w Weekly) validate() error {
	if !ruleID.MatchString(w.ID) {
		return fmt.Errorf("id %q", w.ID)
	}
	if w.Timezone == "" || w.Timezone == "Local" {
		return fmt.Errorf("timezone %q", w.Timezone)
	}
	if err := checkWholeHourZone(w.Timezone); err != nil {
		return err
	}
	if w.ConversionLagWeeks < 0 || w.ConversionLagWeeks > maxConversionLagWeeks {
		return fmt.Errorf("conversion_lag_weeks는 0~%d: %d", maxConversionLagWeeks, w.ConversionLagWeeks)
	}
	if w.CompareDays < 1 || w.CompareDays > maxCompareDays {
		return fmt.Errorf("compare_days는 1~%d: %d", maxCompareDays, w.CompareDays)
	}
	if d := w.IssueBaseline.Days; d < 1 || d > maxBaselineDays {
		return fmt.Errorf("issue_baseline.days는 1~%d: %d", maxBaselineDays, d)
	}
	if w.MinRequests < 1 {
		return fmt.Errorf("min_requests %d", w.MinRequests)
	}
	return nil
}

// CheckWholeHourZone은 주간 보고가 업무 시간대를 읽을 수 있는 시간대인지 본다.
func (s Slow) CheckWholeHourZone() error {
	if err := checkWholeHourZone(s.Timezone); err != nil {
		return fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	return nil
}

// checkWholeHourZone은 UTC와의 차이가 정시 단위가 아닌 시간대를 거부한다. 집계 창이 UTC 정시 단위다.
// 서머타임만 30분인 곳이 있어 한 해의 달마다 본다. 오류 문구는 필드 이름으로 시작한다.
func checkWholeHourZone(name string) error {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return fmt.Errorf("timezone: %w", err)
	}
	for month := time.January; month <= time.December; month++ {
		if _, offset := time.Date(2026, month, 1, 12, 0, 0, 0, time.UTC).In(loc).Zone(); offset%3600 != 0 {
			return fmt.Errorf("timezone %q: UTC와의 차이가 정시 단위가 아님", name)
		}
	}
	return nil
}

// Week는 ISO 주의 [from, to)를 규칙 시간대로 돌려준다. closed까지 끝나지 않은 주는 ErrWeekOpen이다.
func (w Weekly) Week(week string, closed time.Time) (from, to time.Time, err error) {
	// ISO 주의 해석은 로그 규칙과 같다.
	return Logs{Timezone: w.Timezone}.Week(week, closed)
}

// BusinessRanges는 [from, to) 안의 업무 시간대를 시각 순서로 돌려준다. 업무 요일과 시간은 규칙 시간대의 현지 값이다.
// 집계 창이 정시 단위라 구간에 다 들어 있는 시간만 넣는다.
func (s Slow) BusinessRanges(from, to time.Time) ([]sketch.Range, error) {
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return nil, fmt.Errorf("%w: timezone: %w", ErrBadRule, err)
	}
	first := from.Add(time.Hour - 1).Truncate(time.Hour)
	end := to.Truncate(time.Hour)
	y, m, d := from.In(loc).Date()
	var out []sketch.Range
	for day := time.Date(y, m, d, 12, 0, 0, 0, time.UTC); ; day = day.AddDate(0, 0, 1) {
		start, stop := s.businessHours(day, loc)
		if !start.Before(end) {
			return out, nil
		}
		if !s.businessDay(day.Weekday()) {
			continue
		}
		if start.Before(first) {
			start = first.UTC()
		}
		if stop.After(end) {
			stop = end.UTC()
		}
		if start.Before(stop) {
			out = append(out, sketch.Range{From: start, To: stop})
		}
	}
}
