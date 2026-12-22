package rules

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

var muteNow = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)

func muteRuleText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("mute.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func loadedMute(t *testing.T) Mute {
	t.Helper()
	m, err := LoadMute(strings.NewReader(muteRuleText(t)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// history는 하루 간격의 발생 n개에 앞에서부터 voters를 「안 봐도 됐음」으로 하나씩 붙인다.
func history(n int, voters ...string) []MuteOccurrence {
	out := make([]MuteOccurrence, n)
	for i := range out {
		out[i].FiredAt = muteNow.Add(-time.Duration(i+1) * 24 * time.Hour)
		if i < len(voters) {
			out[i].NotNeeded = []string{voters[i]}
		}
	}
	return out
}

func TestMuteEligible(t *testing.T) {
	needed := history(4, "person:a", "person:b")
	needed[3].Needed = []string{"person:c"}
	old := history(4, "person:a", "person:b")
	old[3].FiredAt = muteNow.Add(-336*time.Hour - time.Second)
	edge := history(4, "person:a", "person:b")
	edge[3].FiredAt = muteNow.Add(-336 * time.Hour)
	for name, c := range map[string]struct {
		severity string
		history  []MuteOccurrence
		tally    MuteTally
		want     bool
	}{
		"all_met":               {"ticket", history(4, "person:a", "person:b"), MuteTally{4, 0, 2}, true},
		"three_occurrences":     {"ticket", history(3, "person:a", "person:b"), MuteTally{3, 0, 2}, false},
		"one_needed_vote":       {"ticket", needed, MuteTally{4, 1, 2}, false},
		"outside_lookback":      {"ticket", old, MuteTally{3, 0, 2}, false},
		"lookback_edge":         {"ticket", edge, MuteTally{4, 0, 2}, true},
		"one_person_many_votes": {"ticket", history(4, "person:a", "person:a", "person:a", "person:a"), MuteTally{4, 0, 1}, false},
		"page_never":            {"page", history(4, "person:a", "person:b"), MuteTally{4, 0, 2}, false},
	} {
		t.Run(name, func(t *testing.T) {
			tally, ok := loadedMute(t).Judge(c.severity, c.history, muteNow)
			if ok != c.want || tally != c.tally {
				t.Errorf("%+v %v", tally, ok)
			}
		})
	}
}

func TestLoadMute(t *testing.T) {
	m := loadedMute(t)
	if m.ID != "mute-noisy" || len(m.Version) != 16 || m.Lookback != 336*time.Hour || m.MinOccurrences != 4 ||
		m.MaxNeeded != 0 || m.MinNotNeededPeople != 2 || m.Duration != 72*time.Hour || m.Cooldown != 168*time.Hour {
		t.Errorf("%+v", m)
	}
	want := "14일 동안 5회 발생, 안 봐도 됐음 2명, 봐야 했음 0명(mute-noisy@" + m.Version + ")"
	if got := m.Reason(MuteTally{Occurrences: 5, NotNeeded: 2}); got != want {
		t.Errorf("%s", got)
	}
}

func TestLoadMuteRejects(t *testing.T) {
	text := muteRuleText(t)
	for name, c := range map[string]struct{ old, new string }{
		"one_person":     {"min_not_needed_people: 2", "min_not_needed_people: 1"},
		"no_duration":    {"duration: 72h\n", ""},
		"zero_duration":  {"duration: 72h", "duration: 0s"},
		"short_duration": {"duration: 72h", "duration: 59m"},
		"long_duration":  {"duration: 72h", "duration: 169h"},
		"no_cooldown":    {"cooldown: 168h\n", ""},
		"no_occurrences": {"min_occurrences: 4", "min_occurrences: 0"},
		"negative_max":   {"max_needed: 0", "max_needed: -1"},
		"part_day":       {"lookback: 336h", "lookback: 36h"},
		"unknown_field":  {"max_needed: 0", "max_needed: 0\nauto_apply: true"},
		"schema":         {"mute_rule.v1", "mute_rule.v2"},
		"id":             {"id: mute-noisy", "id: \"\""},
	} {
		t.Run(name, func(t *testing.T) {
			changed := strings.Replace(text, c.old, c.new, 1)
			if changed == text {
				t.Fatal("바꾼 것이 없음")
			}
			if _, err := LoadMute(strings.NewReader(changed)); !errors.Is(err, ErrBadRule) {
				t.Errorf("%v", err)
			}
		})
	}
}
