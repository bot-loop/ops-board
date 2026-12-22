package alert

import (
	"testing"
	"time"
)

func equal(name, value string) Matcher { return Matcher{Name: name, Value: value, IsEqual: true} }

// ownSilence는 이 저장소의 제안이 만드는 모양의 음소거다.
func ownSilence(start time.Time) Silence {
	return Silence{ID: "own", StartsAt: start, EndsAt: start.Add(72 * time.Hour), Matchers: []Matcher{
		equal("alertname", "slo-burn"), equal("service", "demo-shop"), equal("severity", "ticket"),
		equal("subject", "demo-shop-latency")}}
}

// muteDue는 Due의 알림 하나를 음소거 판정에 넣고 막히면 남긴다.
func muteDue(t *testing.T, s *Store, silences []Silence, now time.Time) (Notice, bool) {
	t.Helper()
	got := due(t, s)
	if len(got) != 1 {
		t.Fatalf("알림 %d개: %+v", len(got), got)
	}
	id, ok := Muted(got[0], silences, now)
	if ok {
		if err := s.RecordMuted(t.Context(), got[0], id, now); err != nil {
			t.Fatal(err)
		}
	}
	return got[0], ok
}

// own_silence는 심각도가 오른 뒤에 실행돼 severity 매처만 page를 지키고,
// silence_without_severity는 사람이 넓게 만든 것이라 시작 시각만 page를 지킨다.
func TestMutedAlertRingsOnEscalation(t *testing.T) {
	bare := ownSilence(at)
	bare.Matchers = []Matcher{equal("alertname", "slo-burn")}
	for name, c := range map[string]struct{ first, after Silence }{
		"own_silence":              {ownSilence(at), ownSilence(at.Add(time.Hour + time.Minute))},
		"silence_without_severity": {bare, bare},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			observeAt(t, s, 0, Firing, Ticket)
			if _, ok := muteDue(t, s, []Silence{c.first}, at); !ok {
				t.Fatal("ticket이 막히지 않음")
			}
			observeAt(t, s, time.Hour, Firing, Page)
			n, ok := muteDue(t, s, []Silence{c.after}, at.Add(time.Hour+2*time.Minute))
			if ok || n.Severity != Page || n.Kind != KindFired {
				t.Errorf("%+v %v", n, ok)
			}
		})
	}
}

func TestMutedAlertRingsAfterExpiry(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Ticket)
	silences := []Silence{ownSilence(at)}
	for range 2 {
		if _, ok := muteDue(t, s, silences, at.Add(time.Minute)); !ok {
			t.Fatal("막히지 않음")
		}
	}
	after := at.Add(72 * time.Hour)
	n, ok := muteDue(t, s, silences, after)
	if ok || n.Kind != KindMuteExpired {
		t.Fatalf("%+v %v", n, ok)
	}
	if err := s.MarkNotified(t.Context(), []string{n.ID}, after); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := s.db.QueryRowContext(t.Context(), "SELECT kind FROM notice").Scan(&kind); err != nil || kind != KindMuteExpired {
		t.Errorf("%q %v", kind, err)
	}
	if got := due(t, s); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestMuted(t *testing.T) {
	n := Notice{Occurrence: Occurrence{RuleID: "slo-burn", Subject: "demo-shop-latency", Severity: Ticket}}
	for name, c := range map[string]struct {
		matchers []Matcher
		want     bool
	}{
		"equal":            {[]Matcher{equal("alertname", "slo-burn")}, true},
		"one_differs":      {[]Matcher{equal("alertname", "slo-burn"), equal("subject", "other")}, false},
		"not_equal":        {[]Matcher{{Name: "subject", Value: "other"}}, true},
		"missing_is_empty": {[]Matcher{equal("service", "")}, true},
		"missing_label":    {[]Matcher{equal("service", "demo-shop")}, false},
		"regex":            {[]Matcher{{Name: "subject", Value: "demo-.*", IsRegex: true, IsEqual: true}}, true},
		"regex_anchored":   {[]Matcher{{Name: "subject", Value: "demo", IsRegex: true, IsEqual: true}}, false},
		"regex_either":     {[]Matcher{{Name: "subject", Value: "x|demo", IsRegex: true, IsEqual: true}}, false},
		"regex_negative":   {[]Matcher{{Name: "subject", Value: "demo-.*", IsRegex: true}}, false},
		"bad_regex":        {[]Matcher{{Name: "subject", Value: "(", IsRegex: true}}, false},
		"no_matchers":      {nil, false},
	} {
		s := Silence{ID: "x", Matchers: c.matchers, StartsAt: at, EndsAt: at.Add(time.Hour)}
		if _, got := Muted(n, []Silence{s}, at); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	for name, now := range map[string]time.Time{"before": at.Add(-time.Second), "end": at.Add(time.Hour)} {
		s := Silence{ID: "x", Matchers: []Matcher{equal("alertname", "slo-burn")}, StartsAt: at, EndsAt: at.Add(time.Hour)}
		if _, got := Muted(n, []Silence{s}, now); got {
			t.Errorf("%s: 기간 밖에서 막음", name)
		}
	}
	// 심각도가 오른 뒤에 사람이 만든 음소거는 적용한다.
	n.EscalatedAt, n.Severity = at, Page
	s := Silence{ID: "later", Matchers: []Matcher{equal("alertname", "slo-burn")}, StartsAt: at.Add(time.Second), EndsAt: at.Add(time.Hour)}
	if id, ok := Muted(n, []Silence{s}, at.Add(time.Minute)); !ok || id != "later" {
		t.Errorf("%q %v", id, ok)
	}
}
