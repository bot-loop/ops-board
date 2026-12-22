package rules

import (
	"errors"
	"strings"
	"testing"
)

const issuesText = `{"schema":"ops-board.issues.v1","as_of":"2026-12-28T00:00:00Z","issues":[
{"ref":"o/r#1","dedupe_key":"abc","created_at":"2026-12-02T01:00:00Z","closed_at":"2026-12-10T01:00:00Z"},
{"ref":"o/r#2","dedupe_key":"def","created_at":"2026-12-02T01:00:00Z"}]}`

func TestLoadIssues(t *testing.T) {
	got, err := LoadIssues(strings.NewReader(issuesText))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.List) != 2 || got.List[0].ClosedAt.IsZero() || !got.List[1].ClosedAt.IsZero() || got.AsOf.IsZero() {
		t.Fatalf("%+v", got)
	}
}

func TestLoadIssuesRejects(t *testing.T) {
	for name, text := range map[string]string{
		"not_json":      "x",
		"trailing":      issuesText + "{}",
		"schema":        strings.Replace(issuesText, "issues.v1", "issues.v2", 1),
		"no_as_of":      `{"schema":"ops-board.issues.v1","issues":[]}`,
		"no_issues":     `{"schema":"ops-board.issues.v1","as_of":"2026-12-28T00:00:00Z"}`,
		"unknown_field": strings.Replace(issuesText, `"ref":"o/r#1"`, `"ref":"o/r#1","by":"x"`, 1),
		"no_ref":        strings.Replace(issuesText, "o/r#1", "", 1),
		"control_ref":   strings.Replace(issuesText, "o/r#1", `a\nb`, 1),
		"long_key":      strings.Replace(issuesText, "abc", strings.Repeat("a", 201), 1),
		"no_created":    strings.Replace(issuesText, `"created_at":"2026-12-02T01:00:00Z",`, "", 1),
		"closed_first":  strings.Replace(issuesText, "2026-12-10", "2026-12-01", 1),
	} {
		if _, err := LoadIssues(strings.NewReader(text)); !errors.Is(err, ErrBadIssues) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
