package rules

// 주간 차단 보고 규칙이다. 계약은 docs/design/v0.3.md의 #17 절에 있다.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"go.yaml.in/yaml/v4"
)

const (
	blockReportSchema = "ops-board.block_report_rule.v1"
	maxExpiryGrace    = day
)

// BlockReport는 주간 차단 보고 규칙이다. LoadBlockReport로만 만든다.
type BlockReport struct {
	ID, Version, Timezone string
	ExpiryGrace           time.Duration // 만료 뒤 지워질 때까지 봐주는 시간
}

type blockReportFile struct {
	Schema   string `yaml:"schema"`
	ID       string `yaml:"id"`
	Timezone string `yaml:"timezone"`
	// 빠뜨린 값이 0으로 읽히지 않게 포인터로 받는다.
	ExpiryGrace *time.Duration `yaml:"expiry_grace"`
}

// LoadBlockReport는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadBlockReport(r io.Reader) (BlockReport, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return BlockReport{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f blockReportFile
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return BlockReport{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if err := f.validate(); err != nil {
		return BlockReport{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	return BlockReport{ID: f.ID, Version: hex.EncodeToString(sum[:8]), Timezone: f.Timezone,
		ExpiryGrace: *f.ExpiryGrace}, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (f blockReportFile) validate() error {
	if f.Schema != blockReportSchema {
		return fmt.Errorf("schema %q", f.Schema)
	}
	if !ruleID.MatchString(f.ID) {
		return fmt.Errorf("id %q", f.ID)
	}
	if f.Timezone == "" || f.Timezone == "Local" {
		return fmt.Errorf("timezone %q", f.Timezone)
	}
	if _, err := time.LoadLocation(f.Timezone); err != nil {
		return fmt.Errorf("timezone: %w", err)
	}
	if f.ExpiryGrace == nil {
		return fmt.Errorf("expiry_grace가 없음")
	}
	if g := *f.ExpiryGrace; g < 0 || g > maxExpiryGrace {
		return fmt.Errorf("expiry_grace는 0s~%s: %s", maxExpiryGrace, g)
	}
	return nil
}

// Week는 ISO 주의 [from, to)를 규칙 시간대로 돌려준다. now까지 끝나지 않은 주는 ErrWeekOpen이다.
func (b BlockReport) Week(week string, now time.Time) (from, to time.Time, err error) {
	return Logs{Timezone: b.Timezone}.Week(week, now)
}
