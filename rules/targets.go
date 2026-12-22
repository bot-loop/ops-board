package rules

// 이슈 제안의 대상 규칙이다. 계약은 docs/design/v0.2.md의 #10 절에 있다.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"

	"go.yaml.in/yaml/v4"
)

const issueTargetsSchema = "ops-board.issue_targets.v1"

// ontology create_issue의 파라미터 상한이다.
const (
	maxContainerBytes = 200
	maxLabels         = 10
	maxLabelBytes     = 200
)

var containerForms = map[string]*regexp.Regexp{
	"github": regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`),
	"jira":   regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,19}$`),
}

// IssueTargets는 서비스마다 이슈를 만들 곳이다. LoadIssueTargets로만 만든다.
type IssueTargets struct {
	ID      string        `yaml:"id"`
	Version string        `yaml:"-"` // 파일 바이트의 SHA-256 앞 16자
	Targets []IssueTarget `yaml:"targets"`
}

// IssueTarget은 서비스 하나의 줄이다.
type IssueTarget struct {
	Service   string   `yaml:"service"`
	Tracker   string   `yaml:"tracker"` // github, jira
	Container string   `yaml:"container"`
	Labels    []string `yaml:"labels"`
}

type issueTargetsFile struct {
	Schema       string `yaml:"schema"`
	IssueTargets `yaml:",inline"`
}

// LoadIssueTargets는 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadIssueTargets(r io.Reader) (IssueTargets, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return IssueTargets{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f issueTargetsFile
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return IssueTargets{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != issueTargetsSchema {
		return IssueTargets{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return IssueTargets{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.IssueTargets, nil
}

// validate의 오류 문구는 필드 이름으로 시작한다.
func (t IssueTargets) validate() error {
	if !ruleID.MatchString(t.ID) {
		return fmt.Errorf("id %q", t.ID)
	}
	if len(t.Targets) == 0 {
		return fmt.Errorf("targets가 비어 있음")
	}
	seen := map[string]bool{}
	for _, x := range t.Targets {
		if x.Service == "" || seen[x.Service] {
			return fmt.Errorf("targets.service가 비었거나 반복: %q", x.Service)
		}
		seen[x.Service] = true
		form, ok := containerForms[x.Tracker]
		if !ok {
			return fmt.Errorf("targets.tracker는 github, jira: %q", x.Tracker)
		}
		if len(x.Container) > maxContainerBytes || !form.MatchString(x.Container) {
			return fmt.Errorf("targets.container %q", x.Container)
		}
		if len(x.Labels) > maxLabels {
			return fmt.Errorf("targets.labels는 %d개까지", maxLabels)
		}
		for _, l := range x.Labels {
			if l == "" || len(l) > maxLabelBytes {
				return fmt.Errorf("targets.labels의 값은 1~%d바이트: %q", maxLabelBytes, l)
			}
		}
	}
	return nil
}

// Target은 service의 줄을 돌려준다.
func (t IssueTargets) Target(service string) (IssueTarget, bool) {
	for _, x := range t.Targets {
		if x.Service == service {
			return x, true
		}
	}
	return IssueTarget{}, false
}
