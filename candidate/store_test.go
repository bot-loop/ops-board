package candidate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/internal/sqlitedb"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

func openAt(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func newStore(t *testing.T) *Store {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "c.db"))
}

func opened(t *testing.T) (*Store, string) {
	t.Helper()
	s := newStore(t)
	return s, apply(t, s, one(d1, rules.Satisfied), now)[0].Fingerprint
}

func TestStoreKeepsDecisionAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	s := openAt(t, path)
	apply(t, s, one(d1, rules.Satisfied), now)
	suppress(t, s, "2027-03-31")
	if r := only(t, openAt(t, path)); r.State != StateSuppressed || r.SuppressReason != "배치 API" {
		t.Fatalf("r = %+v", r)
	}
}

func TestOpenLeavesForeignFileUnchanged(t *testing.T) {
	// sketch 저장소는 user_version이 같아 표를 봐야 가른다.
	path := filepath.Join(t.TempDir(), "sketch.db")
	other, err := sketch.Open(t.Context(), path, sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path); !errors.Is(err, sqlitedb.ErrSchema) {
		t.Fatalf("err = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("거부한 파일이 바뀜", err)
	}
}

func TestOpenUpgradesV1Candidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sqlitedb.Open(t.Context(), path, []string{schemaSQL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fp := strings.Repeat("a", 64)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO candidate VALUES (?, 'a', 'GET', '/x', 'slow-p50', 'suppressed',
		400, 3, '2026-12-01', '2026-12-18', 1, '2026-12-10', NULL, 'kim', '배치', '2027-01-01', 'issue:1', 7)`, fp); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO candidate_event (fingerprint, at, to_state, cause)
		VALUES (?, 7, 'suppressed', 'human')`, fp); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openAt(t, path)
	want := Record{Fingerprint: fp, Kind: KindSlow, Key: sketch.Key{Service: "a", Method: "GET", Route: "/x"}, RuleID: "slow-p50",
		State: StateSuppressed, LevelMS: 400, SlowDays: 3, FirstSeenOn: "2026-12-01", LastSeenOn: "2026-12-18", ReturnCount: 1,
		ReturnedOn: "2026-12-10", SuppressedBy: "kim", SuppressReason: "배치", SuppressedUntil: "2027-01-01", IssueRef: "issue:1",
		ChangedAt: time.Unix(7, 0).UTC()}
	if r := only(t, s); r != want {
		t.Fatalf("r = %+v", r)
	}
	wantCauses(t, s, causeHuman)
}

func TestSuppressedIsNotOpen(t *testing.T) {
	s, _ := opened(t)
	suppress(t, s, "2027-03-31")
	open, err := s.List(t.Context(), StateOpen)
	if err != nil || len(open) != 0 {
		t.Fatal(open, err)
	}
	got, err := s.List(t.Context(), StateSuppressed, StateResolved)
	if err != nil || len(got) != 1 || got[0].SuppressedBy != "kim" || got[0].SuppressedUntil != "2027-03-31" {
		t.Fatal(got, err)
	}
}

func TestSchemaRejectsSuppressedWithoutReason(t *testing.T) {
	s, fp := opened(t)
	for name, set := range map[string]string{
		"suppressed_without_reason": "state = 'suppressed'",
		"open_with_reason":          "suppressed_by = 'kim', suppress_reason = 'r', suppressed_until = '2027-01-01'",
		"reason_without_until":      "state = 'suppressed', suppressed_by = 'kim', suppress_reason = 'r'",
		"issued_without_ref":        "state = 'issued'",
		"resolved_without_date":     "state = 'resolved'",
	} {
		_, err := s.db.ExecContext(t.Context(), "UPDATE candidate SET "+set+" WHERE fingerprint = ?", fp)
		if err == nil || !strings.Contains(err.Error(), "CHECK") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSuppressRejects(t *testing.T) {
	s, fp := opened(t)
	for name, c := range map[string]struct{ by, reason, until string }{
		"no_until":        {"kim", "r", ""},
		"bad_until":       {"kim", "r", "2027-01-32"},
		"past":            {"kim", "r", "2026-12-21"},
		"too_long":        {"kim", "r", "2027-06-21"},
		"no_by":           {"", "r", "2027-01-01"},
		"long_by":         {strings.Repeat("a", 201), "r", "2027-01-01"},
		"no_reason":       {"kim", "", "2027-01-01"},
		"long_reason":     {"kim", strings.Repeat("a", 501), "2027-01-01"},
		"control_char":    {"kim", "a\nb", "2027-01-01"},
		"c1_control_char": {"ki\u0085m", "r", "2027-01-01"},
		"bad_utf8":        {"kim", "\xff", "2027-01-01"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := s.Suppress(t.Context(), fp, c.by, c.reason, c.until, now); !errors.Is(err, ErrBadDecision) {
				t.Errorf("err = %v", err)
			}
		})
	}
	if r := only(t, s); r.State != StateOpen {
		t.Fatalf("r = %+v", r)
	}
	// 경계: 오늘, 180일 뒤, 상한 길이
	if err := s.Suppress(t.Context(), fp, strings.Repeat("a", 200), strings.Repeat("a", 500), "2027-06-20", now); err != nil {
		t.Fatal(err)
	}
	if err := s.Reopen(t.Context(), fp, "kim", "r", now); err != nil {
		t.Fatal(err)
	}
	if err := s.Suppress(t.Context(), fp, "kim", "r", "2026-12-22", now); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionsRejectBadText(t *testing.T) {
	s, fp := opened(t)
	ctx := t.Context()
	for name, err := range map[string]error{
		"issued_ref":     s.MarkIssued(ctx, fp, "kim", "", now),
		"issued_by":      s.MarkIssued(ctx, fp, "", "issue:1", now),
		"resolve_reason": s.Resolve(ctx, fp, "kim", "", now),
		"reopen_reason":  s.Reopen(ctx, fp, "kim", "", now),
	} {
		if !errors.Is(err, ErrBadDecision) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestDecisionTransitions(t *testing.T) {
	type decision func(*Store, string) error
	decisions := map[string]decision{
		"suppress": func(s *Store, fp string) error { return s.Suppress(t.Context(), fp, "kim", "r", "2027-01-01", now) },
		"issued":   func(s *Store, fp string) error { return s.MarkIssued(t.Context(), fp, "kim", "issue:1", now) },
		"resolve":  func(s *Store, fp string) error { return s.Resolve(t.Context(), fp, "kim", "r", now) },
		"reopen":   func(s *Store, fp string) error { return s.Reopen(t.Context(), fp, "kim", "r", now) },
	}
	// 각 상태를 만드는 결정과 그 상태에서 되는 결정
	for _, c := range []struct {
		state   State
		make    string
		allowed map[string]State
	}{
		{StateOpen, "", map[string]State{"suppress": StateSuppressed, "issued": StateIssued, "resolve": StateResolved}},
		{StateSuppressed, "suppress", map[string]State{"reopen": StateOpen}},
		{StateIssued, "issued", map[string]State{"resolve": StateResolved}},
		{StateResolved, "resolve", map[string]State{"reopen": StateOpen}},
	} {
		for name, do := range decisions {
			t.Run(string(c.state)+"/"+name, func(t *testing.T) {
				s, fp := opened(t)
				if c.make != "" {
					if err := decisions[c.make](s, fp); err != nil {
						t.Fatal(err)
					}
				}
				err := do(s, fp)
				want, ok := c.allowed[name]
				if !ok {
					want = c.state
				}
				if ok && err != nil || !ok && !errors.Is(err, ErrBadTransition) || only(t, s).State != want {
					t.Errorf("err = %v, r = %+v", err, only(t, s))
				}
			})
		}
	}
}

func TestDecisionUnknownFingerprint(t *testing.T) {
	s, _ := opened(t)
	if err := s.Reopen(t.Context(), strings.Repeat("0", 64), "kim", "r", now); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestResolveRecordsDateAndHistory(t *testing.T) {
	s, fp := opened(t)
	later := now.Add(48 * time.Hour)
	if err := s.Resolve(t.Context(), fp, "kim", "고침", later); err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); r.ResolvedOn != "2026-12-24" || !r.ChangedAt.Equal(later) {
		t.Fatalf("r = %+v", r)
	}
	var from, to, actor, detail string
	if err := s.db.QueryRowContext(t.Context(), `SELECT from_state, to_state, actor, detail FROM candidate_event
		WHERE cause = 'human' AND date IS NULL AND fingerprint = ?`, fp).Scan(&from, &to, &actor, &detail); err != nil {
		t.Fatal(err)
	}
	if from != "open" || to != "resolved" || actor != "kim" || detail != "고침" {
		t.Error(from, to, actor, detail)
	}
}

func TestOpenReadOnlyAndHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	w := openAt(t, path)
	fp := apply(t, w, one(d1, rules.Satisfied), now)[0].Fingerprint
	later := now.Add(time.Hour)
	if err := w.Resolve(t.Context(), fp, "kim", "고침", later); err != nil {
		t.Fatal(err)
	}
	s, err := OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	got, err := s.History(t.Context(), fp)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	want := Event{At: later.UTC().Truncate(time.Second), From: StateOpen, To: StateResolved, Cause: causeHuman, Actor: "kim", Detail: "고침"}
	if got[0].From != "" || got[0].To != StateOpen || got[0].Date != d1 || got[1] != want {
		t.Errorf("%+v", got)
	}
	if got, err := s.History(t.Context(), strings.Repeat("0", 64)); err != nil || len(got) != 0 {
		t.Error(got, err)
	}
	if err := s.Reopen(t.Context(), fp, "kim", "r", later); err == nil {
		t.Error("쓰기 성공")
	}
	// sketch 저장소는 user_version이 다르다. 알림 저장소는 같아 표를 봐야 가른다.
	foreign := filepath.Join(t.TempDir(), "f.db")
	db, err := sqlitedb.Open(t.Context(), foreign, []string{"CREATE TABLE a (v)", "CREATE TABLE b (v)"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReadOnly(t.Context(), foreign); !errors.Is(err, sqlitedb.ErrSchema) {
		t.Errorf("다른 저장소: %v", err)
	}
}
