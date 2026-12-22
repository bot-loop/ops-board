package alert

import (
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/internal/sqlitedb"
)

var at = time.Date(2026, 12, 22, 4, 6, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "alerts.db"))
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

func signal(state SignalState, sev Severity) Signal {
	return Signal{RuleID: "slo-burn", RuleVersion: "v1", Subject: "demo-shop-latency", Service: "demo-shop",
		State: state, Severity: sev, Code: "burn_1h_5m"}
}

func observeAt(t *testing.T, s *Store, offset time.Duration, state SignalState, sev Severity) {
	t.Helper()
	if err := s.Observe(t.Context(), []Signal{signal(state, sev)}, at.Add(offset)); err != nil {
		t.Fatal(err)
	}
}

func due(t *testing.T, s *Store) []Notice {
	t.Helper()
	got, err := s.Due(t.Context(), "slo-burn")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// notify는 내보낼 알림이 하나임을 확인하고 내보낸 것으로 남긴다.
func notify(t *testing.T, s *Store) Notice {
	t.Helper()
	got := due(t, s)
	if len(got) != 1 {
		t.Fatalf("알림 %d개: %+v", len(got), got)
	}
	if err := s.MarkNotified(t.Context(), []string{got[0].ID}, at); err != nil {
		t.Fatal(err)
	}
	return got[0]
}

func occurrences(t *testing.T, s *Store) []Occurrence {
	t.Helper()
	got, err := s.Occurrences(t.Context(), at.Add(-time.Hour), at.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFingerprintGolden(t *testing.T) {
	const want = "9a1fcbd78574b024c470b043f95983e094b12accb27fb26423c16d013cf93f0d"
	if got := Fingerprint("slo-burn", "demo-shop-latency"); got != want {
		t.Errorf("fingerprint = %s", got)
	}
}

func TestFingerprintIgnoresSeverity(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Ticket)
	first := notify(t, s)
	sig := signal(Firing, Page)
	sig.RuleVersion = "v2"
	if err := s.Observe(t.Context(), []Signal{sig}, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := due(t, s)
	if len(got) != 1 || got[0].Fingerprint != first.Fingerprint || got[0].Number != 1 {
		t.Errorf("%+v", got)
	}
}

func TestDueOncePerOccurrence(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Ticket)
	n := notify(t, s)
	if n.Kind != KindFired || n.ID != n.Fingerprint+"-1-ticket" || !n.FiredAt.Equal(at) {
		t.Errorf("%+v", n)
	}
	observeAt(t, s, time.Hour, Firing, Ticket)
	if got := due(t, s); len(got) != 0 {
		t.Fatalf("같은 발생을 다시 냄: %+v", got)
	}
	// 해소된 뒤의 firing은 새 발생이다.
	observeAt(t, s, 2*time.Hour, OK, "")
	observeAt(t, s, 3*time.Hour, Firing, Ticket)
	if n := notify(t, s); n.Number != 2 || n.Kind != KindFired {
		t.Errorf("%+v", n)
	}
	all := occurrences(t, s)
	if len(all) != 2 || !all[0].ResolvedAt.Equal(at.Add(2*time.Hour)) || !all[1].ResolvedAt.IsZero() {
		t.Errorf("%+v", all)
	}
}

func TestDueAgainOnEscalation(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Ticket)
	notify(t, s)
	observeAt(t, s, time.Hour, Firing, Page)
	n := notify(t, s)
	if n.Kind != KindEscalated || n.Severity != Page || n.Number != 1 || !n.EscalatedAt.Equal(at.Add(time.Hour)) {
		t.Errorf("%+v", n)
	}
}

func TestDueOnceWhenFlapping(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Page)
	notify(t, s)
	for i, sev := range []Severity{Ticket, Page, Ticket} {
		observeAt(t, s, time.Duration(i+1)*time.Minute, Firing, sev)
		if got := due(t, s); len(got) != 0 {
			t.Errorf("%s: %+v", sev, got)
		}
	}
}

func TestObserveUnknownKeepsState(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Unknown, "")
	if got := occurrences(t, s); len(got) != 0 {
		t.Fatalf("unknown이 발생을 만듦: %+v", got)
	}
	observeAt(t, s, 0, Firing, Page)
	observeAt(t, s, time.Hour, Unknown, "")
	// 신호가 없는 대상도 그대로 둔다.
	if err := s.Observe(t.Context(), nil, at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := occurrences(t, s)
	if len(got) != 1 || got[0].Severity != Page || !got[0].ResolvedAt.IsZero() {
		t.Errorf("%+v", got)
	}
}

func TestObserveRejectsAndRollsBack(t *testing.T) {
	s := open(t)
	for name, bad := range map[string]Signal{
		"state":    signal("firin", Page),
		"severity": signal(Firing, ""),
	} {
		bad.Subject = "other"
		err := s.Observe(t.Context(), []Signal{signal(Firing, Page), bad}, at)
		if !errors.Is(err, ErrBadSignal) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := occurrences(t, s); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestMarkNotifiedRejectsUnknownID(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Page)
	id := due(t, s)[0].ID
	for _, bad := range []string{"x", Fingerprint("a", "b") + "-1-page", id + "-x", Fingerprint("slo-burn", "demo-shop-latency") + "-1-high"} {
		if err := s.MarkNotified(t.Context(), []string{id, bad}, at); !errors.Is(err, ErrBadNotice) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if got := due(t, s); len(got) != 1 {
		t.Errorf("일부만 남김: %+v", got)
	}
}

func TestOccurrencesOverlap(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Page)
	observeAt(t, s, time.Hour, OK, "")
	for name, c := range map[string]struct {
		from, to time.Duration
		want     int
	}{
		"before": {-2 * time.Hour, 0, 0},
		"inside": {time.Minute, 2 * time.Minute, 1},
		"after":  {2 * time.Hour, 3 * time.Hour, 0},
	} {
		got, err := s.Occurrences(t.Context(), at.Add(c.from), at.Add(c.to))
		if err != nil || len(got) != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestNoticeJSONAndLabels(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Page)
	n := due(t, s)[0]
	b, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	fp := Fingerprint("slo-burn", "demo-shop-latency")
	want := `{"notice_id":"` + fp + `-1-page","kind":"fired","fingerprint":"` + fp + `","occurrence":1,"rule_id":"slo-burn",` +
		`"subject":"demo-shop-latency","service":"demo-shop","severity":"page","code":"burn_1h_5m","fired_at":"2026-12-22T04:06:00Z"}`
	if string(b) != want {
		t.Errorf("%s", b)
	}
	labels := map[string]string{"alertname": "slo-burn", "subject": "demo-shop-latency", "severity": "page", "service": "demo-shop"}
	if got := Labels(n.Occurrence); !maps.Equal(got, labels) {
		t.Errorf("%v", got)
	}
	delete(labels, "service")
	n.Service = ""
	if got := Labels(n.Occurrence); !maps.Equal(got, labels) {
		t.Errorf("%v", got)
	}
}

func TestOpenUpgradesSchema1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.db")
	db, err := sqlitedb.Open(t.Context(), path, []string{schemaSQL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fp := Fingerprint("slo-burn", "demo-shop-latency")
	if _, err := db.ExecContext(t.Context(), `INSERT INTO occurrence
		(fingerprint, number, rule_id, rule_version, subject, severity, code, fired_at)
		VALUES (?, 1, 'slo-burn', 'v1', 'demo-shop-latency', 'ticket', 'burn_72h_6h', ?)`, fp, at.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var version int
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatalf("%d %v", version, err)
	}
	if _, err := s.Vote(t.Context(), Vote{fp, 1, "person:a", VoteNeeded}, at); err != nil {
		t.Fatal(err)
	}
	if got := due(t, s); len(got) != 1 || got[0].Kind != KindFired {
		t.Errorf("%+v", got)
	}
}

func TestOpenUpgradesSchema2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.db")
	db, err := sqlitedb.Open(t.Context(), path, []string{schemaSQL, schemaV2SQL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO mute_proposal (fingerprint, proposed_on, proposal_id)
		VALUES ('f', '2026-12-22', 'p')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var version int
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatalf("%d %v", version, err)
	}
	if got, err := s.LastProposed(t.Context()); err != nil || got["f"] != "2026-12-22" {
		t.Errorf("%v %v", got, err)
	}
	if n, err := s.BlockProposalCount(t.Context(), "g", "c"); err != nil || n != 0 {
		t.Errorf("%d %v", n, err)
	}
}

func TestOpenReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.db")
	w, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	observeAt(t, w, 0, Firing, Page)
	s, err := OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if got := occurrences(t, s); len(got) != 1 || got[0].Severity != Page {
		t.Errorf("%+v", got)
	}
	if err := s.Observe(t.Context(), []Signal{signal(OK, "")}, at.Add(time.Hour)); err == nil {
		t.Error("쓰기 성공")
	}
	old := filepath.Join(t.TempDir(), "old.db")
	db, err := sqlitedb.Open(t.Context(), old, []string{schemaSQL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReadOnly(t.Context(), old); !errors.Is(err, ErrSchema) {
		t.Errorf("옛 스키마: %v", err)
	}
}

func TestPeriodStats(t *testing.T) {
	s := open(t)
	// 첫 발생은 ticket과 page로 두 번 내보내고 표를 둘 받는다.
	observeAt(t, s, 0, Firing, Ticket)
	first := notify(t, s)
	observeAt(t, s, time.Minute, Firing, Page)
	notify(t, s)
	for _, person := range []string{"person:a", "person:b"} {
		if _, err := s.Vote(t.Context(), Vote{first.Fingerprint, 1, person, VoteNeeded}, at); err != nil {
			t.Fatal(err)
		}
	}
	// 둘째 발생은 표가 없다.
	observeAt(t, s, 2*time.Minute, OK, "")
	observeAt(t, s, 3*time.Minute, Firing, Ticket)
	notify(t, s)

	got, err := s.PeriodStats(t.Context(), at, at.Add(time.Second))
	if want := (PeriodStats{Page: 1, Ticket: 2, Notified: 2, Voted: 1}); err != nil || got != want {
		t.Fatalf("%+v %v", got, err)
	}
	for name, r := range map[string][2]time.Time{
		"before": {at.Add(-time.Hour), at},
		"after":  {at.Add(time.Second), at.Add(time.Hour)},
	} {
		if got, err := s.PeriodStats(t.Context(), r[0], r[1]); err != nil || got != (PeriodStats{}) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}
