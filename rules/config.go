// Package rules는 sketch에 누적한 값으로 후보 규칙을 판정한다. 문턱값은 규칙 파일이 정한다.
// 계약은 docs/design/v0.1.md의 #3 절에 있다.
package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"time"

	"go.yaml.in/yaml/v4"
)

const (
	slowSchema = "ops-board.slow_rule.v1"
	// maxLookbackDays는 sketch의 보관 기간(35일) 안에 드는 값이다.
	maxLookbackDays = 28
	maxLevels       = 5
)

var ruleID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$`)

// weekdayNames의 위치는 time.Weekday 값이다.
var weekdayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Slow는 늘 느린 엔드포인트 규칙이다. LoadSlow로만 만든다.
type Slow struct {
	ID            string   `yaml:"id"`
	Version       string   `yaml:"-"` // 파일 바이트의 SHA-256 앞 16자
	Timezone      string   `yaml:"timezone"`
	BusinessDays  []string `yaml:"business_days"`
	BusinessHours struct {
		From int `yaml:"from"` // 현지 [From, To) 정시
		To   int `yaml:"to"`
	} `yaml:"business_hours"`
	LevelsMS           []float64 `yaml:"levels_ms"`
	LookbackDays       int       `yaml:"lookback_days"`
	MinSlowDays        int       `yaml:"min_slow_days"`
	MinRequestsPerDay  int64     `yaml:"min_requests_per_day"`
	MinRequestsPerHour int64     `yaml:"min_requests_per_hour"`
	Stopped            struct {
		QuietHours    int   `yaml:"quiet_hours"`
		MinActiveDays int   `yaml:"min_active_days"`
		MinRequests   int64 `yaml:"min_requests"`
	} `yaml:"stopped"`
	// Evidence는 후보에 붙일 trace 근거의 상한이다.
	Evidence struct {
		MaxCandidates      int `yaml:"max_candidates"`
		SampleTraces       int `yaml:"sample_traces"`
		TopSpans           int `yaml:"top_spans"`
		SequentialMinCalls int `yaml:"sequential_min_calls"`
	} `yaml:"evidence"`
}

type slowFile struct {
	Schema string `yaml:"schema"`
	Slow   `yaml:",inline"`
}

// LoadSlow는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadSlow(r io.Reader) (Slow, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Slow{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f slowFile
	// from을 빠뜨리면 0시로 읽히지 않고 범위 검사에 걸리게 한다.
	f.BusinessHours.From = -1
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Slow{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != slowSchema {
		return Slow{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return Slow{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.Slow, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (s Slow) validate() error {
	if !ruleID.MatchString(s.ID) {
		return fmt.Errorf("id %q", s.ID)
	}
	// ""와 "Local"은 LoadLocation이 받지만 IANA 이름이 아니다.
	if s.Timezone == "" || s.Timezone == "Local" {
		return fmt.Errorf("timezone %q", s.Timezone)
	}
	if _, err := time.LoadLocation(s.Timezone); err != nil {
		return fmt.Errorf("timezone: %w", err)
	}
	if len(s.BusinessDays) == 0 {
		return fmt.Errorf("business_days가 비어 있음")
	}
	for i, d := range s.BusinessDays {
		if !slices.Contains(weekdayNames, d) || slices.Contains(s.BusinessDays[:i], d) {
			return fmt.Errorf("business_days의 %q: 모르는 요일이거나 중복", d)
		}
	}
	if h := s.BusinessHours; h.From < 0 || h.From >= h.To || h.To > 24 {
		return fmt.Errorf("business_hours %d~%d", h.From, h.To)
	}
	if n := len(s.LevelsMS); n < 1 || n > maxLevels {
		return fmt.Errorf("levels_ms는 1~%d개: %d", maxLevels, n)
	}
	prev := 0.0
	for _, v := range s.LevelsMS {
		// NaN도 거부하도록 큰지를 묻는다.
		if !(v > prev) || math.IsInf(v, 1) {
			return fmt.Errorf("levels_ms는 0보다 큰 오름차순: %v", s.LevelsMS)
		}
		prev = v
	}
	if s.LookbackDays < 1 || s.LookbackDays > maxLookbackDays {
		return fmt.Errorf("lookback_days는 1~%d: %d", maxLookbackDays, s.LookbackDays)
	}
	if most := s.minBusinessDays(); s.MinSlowDays < 1 || s.MinSlowDays > most {
		return fmt.Errorf("min_slow_days는 1~%d(lookback_days 안의 업무일 수): %d", most, s.MinSlowDays)
	}
	if s.MinRequestsPerDay < 1 {
		return fmt.Errorf("min_requests_per_day %d", s.MinRequestsPerDay)
	}
	if s.MinRequestsPerHour < 1 {
		return fmt.Errorf("min_requests_per_hour %d", s.MinRequestsPerHour)
	}
	if q := s.Stopped.QuietHours; q < 1 || q > s.BusinessHours.To-s.BusinessHours.From {
		return fmt.Errorf("stopped.quiet_hours %d", q)
	}
	if s.Stopped.MinActiveDays < 1 {
		return fmt.Errorf("stopped.min_active_days %d", s.Stopped.MinActiveDays)
	}
	if s.Stopped.MinRequests < 1 {
		return fmt.Errorf("stopped.min_requests %d", s.Stopped.MinRequests)
	}
	ev := s.Evidence
	for _, f := range []struct {
		name        string
		value       int
		least, most int
	}{
		{"max_candidates", ev.MaxCandidates, 1, 100},
		{"sample_traces", ev.SampleTraces, 1, 10},
		{"top_spans", ev.TopSpans, 1, 20},
		{"sequential_min_calls", ev.SequentialMinCalls, 2, 100},
	} {
		if f.value < f.least || f.value > f.most {
			return fmt.Errorf("evidence.%s는 %d~%d: %d", f.name, f.least, f.most, f.value)
		}
	}
	return nil
}

// BusinessRange는 현지 날짜 2006-01-02의 업무 시간대를 UTC로 돌려준다.
func (s Slow) BusinessRange(date string) (from, to time.Time, err error) {
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: timezone: %w", ErrBadRule, err)
	}
	day, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: %q", ErrBadDate, date)
	}
	from, to = s.businessHours(day, loc)
	return from, to, nil
}

func (s Slow) businessDay(d time.Weekday) bool {
	return slices.Contains(s.BusinessDays, weekdayNames[d])
}

// minBusinessDays는 어느 요일에 시작하든 lookback_days 안에 들어 있는 업무일 수의 최솟값이다.
func (s Slow) minBusinessDays() int {
	least := s.LookbackDays
	for first := range 7 {
		n := 0
		for i := range s.LookbackDays {
			if s.businessDay(time.Weekday((first + i) % 7)) {
				n++
			}
		}
		least = min(least, n)
	}
	return least
}
