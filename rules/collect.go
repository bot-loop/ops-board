package rules

// 수집 멈춤 판정이다. 계약은 docs/design/v0.2.md의 #12 절에 있다.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/bot-loop/ops-board/export"
	"github.com/bot-loop/ops-board/sketch"
)

const collectSchema = "ops-board.collect_rule.v1"

// 수집 멈춤의 원인 코드다.
const (
	CodeCollectStopped = "collect_stopped" // 성공한 collect가 없거나 오래됨
	CodeNoSpans        = "no_spans"        // collect는 돌지만 기대 시간대에 받은 span이 없음
)

// Collect는 수집 멈춤 규칙이다. LoadCollect로만 만든다.
type Collect struct {
	ID         string        `yaml:"id"`
	Version    string        `yaml:"-"` // 파일 바이트의 SHA-256 앞 16자
	Bot        string        `yaml:"bot"`
	Severity   string        `yaml:"severity"` // ticket, page
	MaxRunAge  time.Duration `yaml:"max_run_age"`
	QuietHours int           `yaml:"quiet_hours"`
	// Expected는 요청이 있어야 하는 현지 요일과 시간대다.
	Expected struct {
		Timezone string   `yaml:"timezone"`
		Days     []string `yaml:"days"`
		Hours    struct {
			From int `yaml:"from"` // 현지 [From, To) 정시
			To   int `yaml:"to"`
		} `yaml:"hours"`
	} `yaml:"expected"`
}

type collectFile struct {
	Schema  string `yaml:"schema"`
	Collect `yaml:",inline"`
}

// LoadCollect는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadCollect(r io.Reader) (Collect, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Collect{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f collectFile
	// from을 빠뜨리면 0시로 읽히지 않고 범위 검사에 걸리게 한다.
	f.Expected.Hours.From = -1
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Collect{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != collectSchema {
		return Collect{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return Collect{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.Collect, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (c Collect) validate() error {
	if !ruleID.MatchString(c.ID) {
		return fmt.Errorf("id %q", c.ID)
	}
	if !ruleID.MatchString(c.Bot) {
		return fmt.Errorf("bot %q", c.Bot)
	}
	if c.Severity != "ticket" && c.Severity != "page" {
		return fmt.Errorf("severity %q", c.Severity)
	}
	if c.MaxRunAge < time.Hour || c.MaxRunAge > 48*time.Hour {
		return fmt.Errorf("max_run_age는 1h~48h: %s", c.MaxRunAge)
	}
	e := c.Expected
	// ""와 "Local"은 LoadLocation이 받지만 IANA 이름이 아니다.
	if e.Timezone == "" || e.Timezone == "Local" {
		return fmt.Errorf("expected.timezone %q", e.Timezone)
	}
	if _, err := time.LoadLocation(e.Timezone); err != nil {
		return fmt.Errorf("expected.timezone: %w", err)
	}
	if len(e.Days) == 0 {
		return fmt.Errorf("expected.days가 비어 있음")
	}
	for i, d := range e.Days {
		if !slices.Contains(weekdayNames, d) || slices.Contains(e.Days[:i], d) {
			return fmt.Errorf("expected.days의 %q: 모르는 요일이거나 중복", d)
		}
	}
	if h := e.Hours; h.From < 0 || h.From >= h.To || h.To > 24 {
		return fmt.Errorf("expected.hours %d~%d", h.From, h.To)
	}
	if c.QuietHours < 1 || c.QuietHours > 24 || c.QuietHours > e.Hours.To-e.Hours.From {
		return fmt.Errorf("quiet_hours %d", c.QuietHours)
	}
	return nil
}

// expects는 [start, start+1h) 창이 기대 시간대 안에 모두 드는지다.
func (c Collect) expects(start time.Time, loc *time.Location) bool {
	y, m, d := start.In(loc).Date()
	from := time.Date(y, m, d, c.Expected.Hours.From, 0, 0, 0, loc)
	to := time.Date(y, m, d, c.Expected.Hours.To, 0, 0, 0, loc)
	return slices.Contains(c.Expected.Days, weekdayNames[start.In(loc).Weekday()]) &&
		!start.Before(from) && !start.Add(time.Hour).After(to)
}

// Freshness는 수집 멈춤 판정 결과다.
type Freshness struct {
	Code     string    // 빈 문자열이면 정상
	LastRun  time.Time // 마지막 성공한 collect. 없으면 zero
	Runs     int       // 날짜(UTC) 안의 성공 수
	Received int64     // 날짜(UTC) 안에 받은 서버 span 수
}

// CollectReader는 *sketch.Store가 만족한다.
type CollectReader interface {
	Snapshot(ctx context.Context, from, to time.Time) (sketch.Snapshot, error)
	CollectRuns(ctx context.Context, from, to time.Time) (count int, last time.Time, err error)
}

// CheckCollect는 now 시점에 수집이 멈췄는지 판정한다.
func CheckCollect(ctx context.Context, r CollectReader, rule Collect, now time.Time) (Freshness, error) {
	loc, err := time.LoadLocation(rule.Expected.Timezone)
	if err != nil {
		return Freshness{}, fmt.Errorf("%w: expected.timezone: %w", ErrBadRule, err)
	}
	day := now.UTC().Truncate(24 * time.Hour)
	next := day.Add(24 * time.Hour)
	runs, last, err := r.CollectRuns(ctx, day, next)
	if err != nil {
		return Freshness{}, err
	}
	closed := export.LastClosed(now, export.DefaultGrace)
	quiet := closed.Add(-time.Duration(rule.QuietHours) * time.Hour)
	// 하루가 막 시작했으면 마지막 quiet_hours개의 창이 전날에 걸친다.
	from := day
	if quiet.Before(from) {
		from = quiet
	}
	snap, err := r.Snapshot(ctx, from, next)
	if err != nil {
		return Freshness{}, err
	}

	out := Freshness{LastRun: last, Runs: runs}
	var quietReceived int64
	expected := true
	for _, st := range snap.Stats {
		if !st.Start.Before(day) {
			out.Received += st.Received
		}
		if !st.Start.Before(quiet) && st.Start.Before(closed) {
			quietReceived += st.Received
			expected = expected && rule.expects(st.Start, loc)
		}
	}
	switch {
	// 성공이 없으면 last가 zero라 항상 오래된 것이 된다.
	case now.Sub(last) > rule.MaxRunAge:
		out.Code = CodeCollectStopped
	case expected && quietReceived == 0:
		out.Code = CodeNoSpans
	}
	return out, nil
}
