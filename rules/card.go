package rules

// 알림 초동 카드의 조회 범위와 대상이다. 계약은 docs/design/v0.2.md의 #21 절에 있다.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"go.yaml.in/yaml/v4"
)

const (
	cardSchema = "ops-board.card_rule.v1"
	// maxCardPoints는 range를 step으로 나눈 수의 상한이다.
	maxCardPoints = 500
	// MaxCardTraces는 대표 trace를 고르려고 검색하는 수이고 sample_traces의 상한이다.
	MaxCardTraces = 20
)

// Card는 초동 카드 규칙이다. LoadCard로만 만든다.
type Card struct {
	ID             string        `yaml:"id"`
	Version        string        `yaml:"-"` // 파일 바이트의 SHA-256 앞 16자
	Range          time.Duration `yaml:"range"`
	Step           time.Duration `yaml:"step"`
	CompareOffset  time.Duration `yaml:"compare_offset"`
	DeployLookback time.Duration `yaml:"deploy_lookback"`
	SampleTraces   int           `yaml:"sample_traces"`
	Targets        []CardTarget  `yaml:"targets"`
}

// CardTarget은 SLO 하나의 trace 조건과 배포 위치다.
type CardTarget struct {
	SLO   string `yaml:"slo"`
	Trace struct {
		MinMS  int64  `yaml:"min_ms"`
		Status string `yaml:"status"` // error
	} `yaml:"trace"`
	// Namespace와 Deployment는 둘 다 있거나 둘 다 없다.
	Namespace  string `yaml:"namespace"`
	Deployment string `yaml:"deployment"`
}

type cardFile struct {
	Schema string `yaml:"schema"`
	Card   `yaml:",inline"`
}

// LoadCard는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadCard(r io.Reader) (Card, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Card{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f cardFile
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Card{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != cardSchema {
		return Card{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return Card{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.Card, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (c Card) validate() error {
	if !ruleID.MatchString(c.ID) {
		return fmt.Errorf("id %q", c.ID)
	}
	if !wholeSeconds(c.Range) || !wholeSeconds(c.Step) || c.Range/c.Step < 1 || c.Range > maxCardPoints*c.Step {
		return fmt.Errorf("range/step은 1~%d인 초 단위: %s/%s", maxCardPoints, c.Range, c.Step)
	}
	if !wholeSeconds(c.CompareOffset) || !wholeSeconds(c.DeployLookback) {
		return fmt.Errorf("compare_offset과 deploy_lookback은 양의 초 단위: %s, %s", c.CompareOffset, c.DeployLookback)
	}
	if c.SampleTraces < 1 || c.SampleTraces > MaxCardTraces {
		return fmt.Errorf("sample_traces는 1~%d: %d", MaxCardTraces, c.SampleTraces)
	}
	if len(c.Targets) == 0 {
		return errors.New("targets가 비어 있음")
	}
	for i, t := range c.Targets {
		if !sloID.MatchString(t.SLO) || slices.ContainsFunc(c.Targets[:i], func(o CardTarget) bool { return o.SLO == t.SLO }) {
			return fmt.Errorf("targets.slo %q: 형식이 다르거나 중복", t.SLO)
		}
		if t.Trace.MinMS < 0 || (t.Trace.Status != "" && t.Trace.Status != "error") || (t.Trace.MinMS > 0) == (t.Trace.Status == "error") {
			return fmt.Errorf("targets.%s.trace는 min_ms(양수)와 status: error 가운데 하나", t.SLO)
		}
		if (t.Namespace == "") != (t.Deployment == "") {
			return fmt.Errorf("targets.%s: namespace와 deployment는 함께 적음", t.SLO)
		}
	}
	return nil
}
