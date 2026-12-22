package rules

// 운영 로그의 조용한 오류 규칙이다. 계약은 docs/design/v0.2.md의 #22 절에 있다.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"time"

	"go.yaml.in/yaml/v4"
)

const (
	logSchema = "ops-board.log_rule.v1"
	// maxNewLogsPerWeek는 이슈가 정한 상한이라 설정으로 넘길 수 없다.
	maxNewLogsPerWeek = 5
)

var (
	ErrBadWeek  = errors.New("rules: 주는 2006-W01 형식의 ISO 주")
	ErrWeekOpen = errors.New("rules: 주가 아직 닫히지 않음")

	isoWeek  = regexp.MustCompile(`^([0-9]{4})-W([0-9]{2})$`)
	repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// Logs는 로그 오류 후보 규칙이다. LoadLogs로만 만든다.
type Logs struct {
	ID            string      `yaml:"id"`
	Version       string      `yaml:"-"` // 파일 바이트의 SHA-256 앞 16자
	Timezone      string      `yaml:"timezone"`
	MinCount      int         `yaml:"min_count"`
	MinDays       int         `yaml:"min_days"`
	MaxNewPerWeek int         `yaml:"max_new_per_week"`
	MaxTemplates  int         `yaml:"max_templates"`
	Sources       []LogSource `yaml:"sources"`
}

// LogSource는 서비스의 코드 저장소와 읽기 전용 사본이다.
type LogSource struct {
	Service  string `yaml:"service"`
	Repo     string `yaml:"repo"`
	Checkout string `yaml:"checkout"` // 비면 코드 대조를 하지 않음
}

type logFile struct {
	Schema string `yaml:"schema"`
	Logs   `yaml:",inline"`
}

// LoadLogs는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadLogs(r io.Reader) (Logs, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Logs{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f logFile
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Logs{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != logSchema {
		return Logs{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return Logs{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.Logs, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (l Logs) validate() error {
	if !ruleID.MatchString(l.ID) {
		return fmt.Errorf("id %q", l.ID)
	}
	if l.Timezone == "" || l.Timezone == "Local" {
		return fmt.Errorf("timezone %q", l.Timezone)
	}
	if _, err := time.LoadLocation(l.Timezone); err != nil {
		return fmt.Errorf("timezone: %w", err)
	}
	if l.MinCount < 1 {
		return fmt.Errorf("min_count %d", l.MinCount)
	}
	if l.MinDays < 1 || l.MinDays > 7 {
		return fmt.Errorf("min_days는 1~7: %d", l.MinDays)
	}
	if l.MaxNewPerWeek < 1 || l.MaxNewPerWeek > maxNewLogsPerWeek {
		return fmt.Errorf("max_new_per_week는 1~%d: %d", maxNewLogsPerWeek, l.MaxNewPerWeek)
	}
	if l.MaxTemplates < 1 {
		return fmt.Errorf("max_templates %d", l.MaxTemplates)
	}
	for i, s := range l.Sources {
		if s.Service == "" || slices.ContainsFunc(l.Sources[:i], func(o LogSource) bool { return o.Service == s.Service }) {
			return fmt.Errorf("sources의 service %q: 비었거나 중복", s.Service)
		}
		if !repoName.MatchString(s.Repo) {
			return fmt.Errorf("sources의 repo %q", s.Repo)
		}
	}
	return nil
}

// Week는 ISO 주의 [from, to)를 규칙 시간대로 돌려준다. closed까지 끝나지 않은 주는 ErrWeekOpen이다.
func (l Logs) Week(week string, closed time.Time) (from, to time.Time, err error) {
	loc, err := time.LoadLocation(l.Timezone)
	if err != nil {
		return from, to, fmt.Errorf("%w: timezone: %w", ErrBadRule, err)
	}
	m := isoWeek.FindStringSubmatch(week)
	if m == nil {
		return from, to, fmt.Errorf("%w: %q", ErrBadWeek, week)
	}
	year, _ := strconv.Atoi(m[1]) // 정규식이 숫자만 받는다
	number, _ := strconv.Atoi(m[2])
	// 1월 4일은 언제나 1주에 있다.
	jan4 := time.Date(year, 1, 4, 0, 0, 0, 0, time.UTC)
	monday := jan4.AddDate(0, 0, -(int(jan4.Weekday())+6)%7+7*(number-1))
	if y, w := monday.ISOWeek(); y != year || w != number {
		return from, to, fmt.Errorf("%w: %q", ErrBadWeek, week)
	}
	from = time.Date(monday.Year(), monday.Month(), monday.Day(), 0, 0, 0, 0, loc)
	to = from.AddDate(0, 0, 7)
	if to.After(closed) {
		return from, to, fmt.Errorf("%w: %s", ErrWeekOpen, week)
	}
	return from, to, nil
}
