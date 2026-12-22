package candidate

import (
	"errors"
	"fmt"
	"testing"

	"github.com/bot-loop/ops-board/rules"
)

const (
	logRule = "silent-error"
	week1   = "2026-12-07"
	week2   = "2026-12-14"
	week3   = "2026-12-21"
)

func logError(i, count int) LogError {
	return LogError{Fingerprint: fmt.Sprintf("%064d", i), Service: "a", Template: fmt.Sprintf("error %c", 'a'+i),
		Count: count, Days: 2}
}

func applyLogs(t *testing.T, s *Store, monday string, found ...LogError) LogResult {
	t.Helper()
	got, err := s.ApplyLogErrors(t.Context(), logRule, "v1", monday, 5, found, now)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestApplyLogErrorsStoresFields(t *testing.T) {
	s := newStore(t)
	e := logError(1, 7)
	e.Method, e.Route, e.CodeRepo, e.CodeRef = "GET", "/x", "o/r", "a.go:3"
	applyLogs(t, s, week1, e)
	r := only(t, s)
	if r.Kind != KindLogError || r.Method != "GET" || r.Route != "/x" || r.CodeRepo != "o/r" || r.CodeRef != "a.go:3" ||
		r.LogCount != 7 || r.LogDays != 2 || r.Scope != "" || r.Template != "error b" || r.FirstSeenOn != week1 {
		t.Fatalf("%+v", r)
	}
	// 다음 주의 known은 마지막 본 주만 고친다.
	changed := logError(1, 99)
	got := applyLogs(t, s, week2, changed)
	if r := only(t, s); len(got.Known) != 1 || len(got.New) != 0 || r.LastSeenOn != week2 || r.LogCount != 7 || r.Route != "/x" {
		t.Fatalf("%+v %+v", got, r)
	}
}

func TestApplyLogErrorsOrderAndLimit(t *testing.T) {
	s := newStore(t)
	var found []LogError
	for i := range 7 {
		found = append(found, logError(i, 10+i))
	}
	got := applyLogs(t, s, week1, found...)
	if len(got.New) != 5 || got.OverLimit != 2 || got.New[0].LogCount != 16 || got.New[4].LogCount != 12 {
		t.Fatalf("%+v", got)
	}
}

func decided(t *testing.T, decide func(*Store, string) error) (*Store, LogError) {
	t.Helper()
	s, e := newStore(t), logError(1, 7)
	applyLogs(t, s, week1, e)
	if err := decide(s, e.Fingerprint); err != nil {
		t.Fatal(err)
	}
	return s, e
}

func TestApplyLogErrorsKeepsSuppressed(t *testing.T) {
	for name, c := range map[string]struct {
		decide func(*Store, string) error
		state  State
	}{
		"suppressed": {func(s *Store, fp string) error { return s.Suppress(t.Context(), fp, "kim", "r", "2027-01-01", now) }, StateSuppressed},
		"issued":     {func(s *Store, fp string) error { return s.MarkIssued(t.Context(), fp, "kim", "issue:1", now) }, StateIssued},
	} {
		t.Run(name, func(t *testing.T) {
			s, e := decided(t, c.decide)
			got := applyLogs(t, s, week2, e)
			if r := only(t, s); len(got.New)+len(got.Returned) != 0 || len(got.Known) != 1 || r.State != c.state {
				t.Fatalf("%+v %+v", got, r)
			}
		})
	}
}

func TestApplyLogErrorsReturns(t *testing.T) {
	t.Run("expired_suppression", func(t *testing.T) {
		s, e := decided(t, func(s *Store, fp string) error { return s.Suppress(t.Context(), fp, "kim", "r", "2026-12-22", now) })
		applyLogs(t, s, week2, e) // 기한이 그 주 월요일 뒤라 아직 거절
		got := applyLogs(t, s, "2026-12-28", e)
		if r := only(t, s); len(got.Returned) != 1 || r.State != StateOpen || r.ReturnCount != 1 || r.SuppressedBy != "" {
			t.Fatalf("%+v %+v", got, r)
		}
	})
	t.Run("resolved", func(t *testing.T) {
		s, e := decided(t, func(s *Store, fp string) error { return s.Resolve(t.Context(), fp, "kim", "r", now) })
		if got := applyLogs(t, s, week1, e); len(got.Known) != 1 || only(t, s).State != StateResolved {
			t.Fatalf("같은 주: %+v", got)
		}
		got := applyLogs(t, s, week2, e)
		if r := only(t, s); len(got.Returned) != 1 || r.State != StateOpen || r.ReturnedOn != week2 || r.ResolvedOn != "" {
			t.Fatalf("%+v %+v", got, r)
		}
		wantCauses(t, s, causeSatisfied, causeHuman, causeReturned)
	})
	t.Run("returned_uses_quota", func(t *testing.T) {
		s, e := decided(t, func(s *Store, fp string) error { return s.Resolve(t.Context(), fp, "kim", "r", now) })
		found := []LogError{e}
		for i := 2; i < 8; i++ {
			found = append(found, logError(i, 1))
		}
		got := applyLogs(t, s, week2, found...)
		if len(got.Returned) != 1 || len(got.New) != 4 || got.OverLimit != 2 {
			t.Fatalf("%+v", got)
		}
		if again := applyLogs(t, s, week2, found...); len(again.New)+len(again.Returned) != 0 || again.OverLimit != 2 {
			t.Fatalf("%+v", again)
		}
	})
}

func TestApplyLogErrorsRejectsOlderWeek(t *testing.T) {
	s := newStore(t)
	applyLogs(t, s, week3)
	if _, err := s.ApplyLogErrors(t.Context(), logRule, "v1", week2, 5, []LogError{logError(1, 1)}, now); !errors.Is(err, ErrStaleDate) {
		t.Fatal(err)
	}
}

// 느린 엔드포인트 판정은 다른 규칙 id의 로그 후보를 건드리지 않는다.
func TestApplySlowIgnoresLogCandidates(t *testing.T) {
	s, e := decided(t, func(s *Store, fp string) error { return s.Suppress(t.Context(), fp, "kim", "r", "2026-12-22", now) })
	apply(t, s, one("2026-12-23", rules.Satisfied), now)
	got, err := s.List(t.Context(), StateSuppressed)
	if err != nil || len(got) != 1 || got[0].Fingerprint != e.Fingerprint {
		t.Fatalf("%+v %v", got, err)
	}
}
