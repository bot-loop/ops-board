package candidate

import (
	"testing"
	"time"

	"github.com/bot-loop/ops-board/rules"
)

const (
	d4 = "2026-12-24"
	d5 = "2026-12-25"
)

// wantReturn은 하나뿐인 후보의 상태와 되돌아옴, 그 날짜의 주간 보고 수를 확인한다.
func wantReturn(t *testing.T, s *Store, state State, count int, on, date string, weekly int) {
	t.Helper()
	if r := only(t, s); r.State != state || r.ReturnCount != count || r.ReturnedOn != on {
		t.Fatalf("state %s, return_count %d, returned_on %q, want %s %d %q", r.State, r.ReturnCount, r.ReturnedOn, state, count, on)
	}
	n, err := s.Returned(t.Context(), date, date)
	if err != nil || n != weekly {
		t.Fatalf("%s의 되돌아온 수 = %d, %v, want %d", date, n, err, weekly)
	}
}

// 되돌아온 날짜를 다시 판정해 닫으면 횟수와 날짜가 남지 않고, 다시 만족하면 되살아난다.
func TestApplySameDateRevertsReturn(t *testing.T) {
	fp := Fingerprint("slow-p50", key)
	for name, c := range map[string]struct {
		// comeBack은 d1에 만든 후보를 d3에 되돌아오게 한다.
		comeBack func(*testing.T, *Store)
		restored State
	}{
		"resolved 뒤 만족": {func(t *testing.T, s *Store) {
			apply(t, s, one(d2, rules.NotSatisfied), now)
			apply(t, s, one(d3, rules.Satisfied), now)
		}, StateOpen},
		"되돌아온 뒤 known 이슈": {func(t *testing.T, s *Store) {
			apply(t, s, one(d2, rules.NotSatisfied), now)
			apply(t, s, known(one(d3, rules.Satisfied), now, "issue:1"), now)
		}, StateIssued},
		"닫힌 이슈": {func(t *testing.T, s *Store) {
			if err := s.MarkIssued(t.Context(), fp, "kim", "issue:1", now); err != nil {
				t.Fatal(err)
			}
			apply(t, s, known(one(d3, rules.Satisfied), now.Add(time.Hour), ""), now.Add(time.Hour))
		}, StateOpen},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			apply(t, s, one(d1, rules.Satisfied), now)
			c.comeBack(t, s)
			wantReturn(t, s, c.restored, 1, d3, d3, 1)
			for range 2 {
				for range 2 {
					out := apply(t, s, one(d3, rules.NotSatisfied), now)
					if len(out) != 1 || out[0] != only(t, s) || out[0].ResolvedOn != d3 {
						t.Fatalf("out = %+v", out)
					}
					wantReturn(t, s, StateResolved, 0, "", d3, 0)
				}
				for range 2 {
					apply(t, s, one(d3, rules.Satisfied), now)
					wantReturn(t, s, c.restored, 1, d3, d3, 1)
				}
			}
			// 취소한 날 뒤에 되돌아오면 첫 번째다.
			apply(t, s, one(d3, rules.NotSatisfied), now)
			apply(t, s, one(d4, rules.Satisfied), now)
			wantReturn(t, s, StateOpen, 1, d4, d4, 1)
		})
	}
}

// 취소는 그 날짜의 것만이다. 앞서 취소한 날짜는 returned_on으로 되살아나지 않는다.
func TestApplyRevertKeepsEarlierReturn(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	apply(t, s, one(d1, rules.NotSatisfied), now)
	apply(t, s, one(d2, rules.Satisfied), now) // 센다
	apply(t, s, one(d2, rules.NotSatisfied), now.Add(time.Hour))
	wantReturn(t, s, StateResolved, 0, "", d2, 0)
	apply(t, s, one(d2, rules.Satisfied), now)
	apply(t, s, one(d3, rules.NotSatisfied), now)
	apply(t, s, one(d4, rules.Satisfied), now) // 취소한다
	wantReturn(t, s, StateOpen, 2, d4, d4, 1)
	apply(t, s, one(d4, rules.NotSatisfied), now)
	wantReturn(t, s, StateResolved, 1, d2, d4, 0)
	apply(t, s, one(d5, rules.Satisfied), now)
	wantReturn(t, s, StateOpen, 2, d5, d5, 1)
	apply(t, s, one(d5, rules.NotSatisfied), now)
	wantReturn(t, s, StateResolved, 1, d2, d5, 0)
}

// 같은 날짜에 두 번 되돌아온 후보는 둘 다 취소하고 둘 다 되살린다.
func TestApplyRevertsBothReturnsOfOneDate(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	apply(t, s, one(d2, rules.NotSatisfied), now)
	apply(t, s, known(one(d3, rules.Satisfied), now, "issue:1"), now)
	apply(t, s, known(one(d3, rules.Satisfied), now.Add(time.Hour), ""), now.Add(time.Hour))
	wantReturn(t, s, StateOpen, 2, d3, d3, 1)
	apply(t, s, one(d3, rules.NotSatisfied), now)
	wantReturn(t, s, StateResolved, 0, "", d3, 0)
	apply(t, s, one(d3, rules.Satisfied), now)
	wantReturn(t, s, StateOpen, 2, d3, d3, 1)
}

// 취소한 뒤 사람이 다시 연 후보는 만족 판정에 되살리고, 사람이 닫거나 거절한 후보는 판정대로 둔다.
func TestApplyRevertThenHumanDecision(t *testing.T) {
	fp := Fingerprint("slow-p50", key)
	reverted := func(t *testing.T) *Store {
		s := newStore(t)
		apply(t, s, one(d1, rules.Satisfied), now)
		apply(t, s, one(d2, rules.NotSatisfied), now)
		apply(t, s, one(d3, rules.Satisfied), now)
		apply(t, s, one(d3, rules.NotSatisfied), now)
		if err := s.Reopen(t.Context(), fp, "kim", "확인", now); err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Run("reopen", func(t *testing.T) {
		s := reverted(t)
		later := now.Add(time.Hour)
		apply(t, s, one(d3, rules.Satisfied), later)
		wantReturn(t, s, StateOpen, 1, d3, d3, 1)
		// 되살린 것은 상태 변경이 아니라 changed_at이 그대로다.
		if r := only(t, s); !r.ChangedAt.Equal(now) {
			t.Errorf("changed_at = %v", r.ChangedAt)
		}
	})
	t.Run("다시 연 뒤 거절", func(t *testing.T) {
		s := reverted(t)
		suppress(t, s, "2027-03-31")
		apply(t, s, one(d3, rules.NotSatisfied), now)
		wantReturn(t, s, StateSuppressed, 0, "", d3, 0)
	})
	t.Run("resolve", func(t *testing.T) {
		s := reverted(t)
		if err := s.Resolve(t.Context(), fp, "kim", "고침", now); err != nil {
			t.Fatal(err)
		}
		apply(t, s, one(d3, rules.Satisfied), now)
		wantReturn(t, s, StateResolved, 0, "", d3, 0)
	})
	t.Run("되돌아온 뒤 거절", func(t *testing.T) {
		s := newStore(t)
		apply(t, s, one(d1, rules.Satisfied), now)
		apply(t, s, one(d2, rules.NotSatisfied), now)
		apply(t, s, one(d3, rules.Satisfied), now)
		suppress(t, s, "2027-03-31")
		apply(t, s, one(d3, rules.NotSatisfied), now)
		wantReturn(t, s, StateSuppressed, 1, d3, d3, 1)
	})
}
