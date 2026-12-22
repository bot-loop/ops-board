package rules

// 음소거 제안 판정이다. 계약은 docs/design/v0.2.md의 #9 절에 있다.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"go.yaml.in/yaml/v4"
)

const muteSchema = "ops-board.mute_rule.v1"

const (
	day             = 24 * time.Hour
	minMuteDuration = time.Hour
	maxMuteDuration = 7 * day // ontology mute_alert의 duration 상한
	minMutePeople   = 2       // 한 사람의 반응만으로 제안하지 않는다
)

// Mute는 음소거 제안 규칙이다. LoadMute로만 만든다.
type Mute struct {
	ID                 string        `yaml:"id"`
	Version            string        `yaml:"-"`        // 파일 바이트의 SHA-256 앞 16자
	Lookback           time.Duration `yaml:"lookback"` // 하루 단위
	MinOccurrences     int           `yaml:"min_occurrences"`
	MaxNeeded          int           `yaml:"max_needed"` // 「봐야 했음」을 누른 사람 수의 상한
	MinNotNeededPeople int           `yaml:"min_not_needed_people"`
	Duration           time.Duration `yaml:"duration"`
	Cooldown           time.Duration `yaml:"cooldown"`
}

type muteFile struct {
	Schema string `yaml:"schema"`
	Mute   `yaml:",inline"`
}

// LoadMute는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadMute(r io.Reader) (Mute, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Mute{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f muteFile
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Mute{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != muteSchema {
		return Mute{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return Mute{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.Mute, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (m Mute) validate() error {
	if !ruleID.MatchString(m.ID) {
		return fmt.Errorf("id %q", m.ID)
	}
	if m.Lookback < day || m.Lookback%day != 0 {
		return fmt.Errorf("lookback은 하루 단위: %s", m.Lookback)
	}
	if m.MinOccurrences < 1 {
		return fmt.Errorf("min_occurrences %d", m.MinOccurrences)
	}
	if m.MaxNeeded < 0 {
		return fmt.Errorf("max_needed %d", m.MaxNeeded)
	}
	if m.MinNotNeededPeople < minMutePeople {
		return fmt.Errorf("min_not_needed_people은 %d 이상: %d", minMutePeople, m.MinNotNeededPeople)
	}
	if m.Duration < minMuteDuration || m.Duration > maxMuteDuration || m.Duration%time.Second != 0 {
		return fmt.Errorf("duration은 %s~%s: %s", minMuteDuration, maxMuteDuration, m.Duration)
	}
	if m.Cooldown <= 0 {
		return fmt.Errorf("cooldown %s", m.Cooldown)
	}
	return nil
}

// MuteOccurrence는 알림 발생 하나와 그 발생에 표를 낸 사람이다.
type MuteOccurrence struct {
	FiredAt           time.Time
	Needed, NotNeeded []string // 사람 id
}

// MuteTally는 lookback 안의 발생 수와 값마다의 사람 수다.
type MuteTally struct{ Occurrences, Needed, NotNeeded int }

// Judge는 알림 하나가 음소거를 제안할 조건을 채우는지 본다. severity는 지금 심각도다.
// 사람은 여러 발생에 투표해도 한 명이다.
func (m Mute) Judge(severity string, history []MuteOccurrence, now time.Time) (MuteTally, bool) {
	var t MuteTally
	needed, notNeeded := map[string]bool{}, map[string]bool{}
	for _, o := range history {
		if o.FiredAt.Before(now.Add(-m.Lookback)) {
			continue
		}
		t.Occurrences++
		for _, p := range o.Needed {
			needed[p] = true
		}
		for _, p := range o.NotNeeded {
			notNeeded[p] = true
		}
	}
	t.Needed, t.NotNeeded = len(needed), len(notNeeded)
	// 호출 알림(page)은 제안하지 않는다.
	return t, severity == "ticket" && t.Occurrences >= m.MinOccurrences &&
		t.Needed <= m.MaxNeeded && t.NotNeeded >= m.MinNotNeededPeople
}

// Reason은 제안의 이유 문장이다. 수만 받으므로 투표자 id가 들어가지 않는다.
func (m Mute) Reason(t MuteTally) string {
	return fmt.Sprintf("%d일 동안 %d회 발생, 안 봐도 됐음 %d명, 봐야 했음 %d명(%s@%s)",
		m.Lookback/day, t.Occurrences, t.NotNeeded, t.Needed, m.ID, m.Version)
}
