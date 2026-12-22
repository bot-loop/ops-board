package rules

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

const validTargets = `schema: ops-board.issue_targets.v1
id: issue-targets
targets:
  - {service: demo-shop, tracker: github, container: bot-loop/ops-board, labels: [performance]}
  - {service: billing, tracker: jira, container: OPS_1}
`

func TestLoadIssueTargetsFile(t *testing.T) {
	f, err := os.Open("issue-targets.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	got, err := LoadIssueTargets(f)
	if err != nil {
		t.Fatal(err)
	}
	x, ok := got.Target("demo-shop")
	if !ok || x.Tracker != "github" || x.Container != "bot-loop/ops-board" || !slices.Equal(x.Labels, []string{"performance"}) {
		t.Errorf("%+v", x)
	}
	if got.ID != "issue-targets" || len(got.Version) != 16 {
		t.Errorf("%+v", got)
	}
}

func TestIssueTargetsLookup(t *testing.T) {
	got, err := LoadIssueTargets(strings.NewReader(validTargets))
	if err != nil {
		t.Fatal(err)
	}
	if x, ok := got.Target("billing"); !ok || x.Container != "OPS_1" || x.Labels != nil {
		t.Errorf("%+v %v", x, ok)
	}
	if _, ok := got.Target("unknown"); ok {
		t.Error("없는 서비스")
	}
}

func TestLoadIssueTargetsRejects(t *testing.T) {
	for name, c := range map[string][2]string{
		"schema":           {"issue_targets.v1", "issue_targets.v2"},
		"unknown_field":    {"id: issue-targets", "id: issue-targets\nextra: 1"},
		"id":               {"id: issue-targets", "id: X"},
		"no_targets":       {validTargets[strings.Index(validTargets, "targets:\n"):], "targets: []\n"},
		"no_service":       {"service: billing", "service: ''"},
		"repeated_service": {"service: billing", "service: demo-shop"},
		"tracker":          {"tracker: jira", "tracker: gitlab"},
		"github_container": {"container: bot-loop/ops-board", "container: bot-loop"},
		"jira_container":   {"container: OPS_1", "container: ops"},
		"long_container":   {"container: bot-loop/ops-board", "container: a/" + strings.Repeat("b", 199)},
		"empty_label":      {"[performance]", "['']"},
		"long_label":       {"[performance]", "[" + strings.Repeat("a", 201) + "]"},
		"many_labels":      {"[performance]", "[a, b, c, d, e, f, g, h, i, j, k]"},
	} {
		t.Run(name, func(t *testing.T) {
			data := strings.Replace(validTargets, c[0], c[1], 1)
			if data == validTargets {
				t.Fatal("바뀌지 않음")
			}
			if _, err := LoadIssueTargets(strings.NewReader(data)); !errors.Is(err, ErrBadRule) {
				t.Errorf("%v", err)
			}
		})
	}
}
