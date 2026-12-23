package candidate

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/internal/sqlitedb"
	"github.com/bot-loop/ops-board/rules"
)

func TestSaveBaselinesKeepsFirst(t *testing.T) {
	s := newStore(t)
	p50 := 420.5
	first := []Baseline{
		{Fingerprint: "a", Ref: "r#1", CreatedAt: time.Unix(10, 0).UTC(), P50MS: &p50, Requests: 300, Days: 14},
		{Fingerprint: "b", Ref: "r#2", CreatedAt: time.Unix(20, 0).UTC(), Days: 14},
	}
	if err := s.SaveBaselines(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	later := 9.0
	again := Baseline{Fingerprint: "a", Ref: "r#1", CreatedAt: time.Unix(10, 0), P50MS: &later, Requests: 1, Days: 7}
	if err := s.SaveBaselines(t.Context(), []Baseline{again}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Baselines(t.Context())
	if err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSaveBaselinesReplacesZeroRequests(t *testing.T) {
	s := newStore(t)
	zero := Baseline{Fingerprint: "a", Ref: "r#1", CreatedAt: time.Unix(10, 0).UTC(), Days: 14}
	if err := s.SaveBaselines(t.Context(), []Baseline{zero}); err != nil {
		t.Fatal(err)
	}
	p50 := 420.5
	full := Baseline{Fingerprint: "a", Ref: "r#1", CreatedAt: time.Unix(10, 0).UTC(), P50MS: &p50, Requests: 300, Days: 7}
	if err := s.SaveBaselines(t.Context(), []Baseline{full}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Baselines(t.Context())
	if err != nil || !reflect.DeepEqual(got, []Baseline{full}) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestReturnedCounts(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	apply(t, s, one(d2, rules.NotSatisfied), now)
	apply(t, s, one(d3, rules.Satisfied), now)
	logError := LogError{Fingerprint: fingerprintOf('e'), Service: "api", Template: "boom", Count: 5, Days: 2}
	logs := func(monday string) {
		t.Helper()
		if _, err := s.ApplyLogErrors(t.Context(), "quiet", "v", monday, 5, []LogError{logError}, now); err != nil {
			t.Fatal(err)
		}
	}
	logs("2026-12-07")
	if err := s.Suppress(t.Context(), logError.Fingerprint, "kim", "r", "2026-12-22", now); err != nil {
		t.Fatal(err)
	}
	logs("2026-12-28") // 거절이 만료돼 되돌아옴

	for name, c := range map[string]struct {
		first, last string
		want        int
	}{
		"new_only":   {d1, d1, 0},
		"slow":       {d3, d3, 1},
		"log_expiry": {"2026-12-28", "2027-01-03", 1},
		"both":       {d1, "2027-01-03", 2},
	} {
		if got, err := s.Returned(t.Context(), c.first, c.last); err != nil || got != c.want {
			t.Errorf("%s: %d %v", name, got, err)
		}
	}
}

// 한 주에 두 번 되돌아온 후보는 하나로 센다.
func TestReturnedCountsCandidateOnce(t *testing.T) {
	s := newStore(t)
	for _, e := range []Evaluation{
		one("2026-12-21", rules.Satisfied),
		one("2026-12-22", rules.NotSatisfied),
		one("2026-12-23", rules.Satisfied),
		one("2026-12-24", rules.NotSatisfied),
		one("2026-12-25", rules.Satisfied),
	} {
		apply(t, s, e, now)
	}
	if r := only(t, s); r.ReturnCount != 2 {
		t.Fatalf("되돌아온 이력 %d건: %+v", r.ReturnCount, r)
	}
	if got, err := s.Returned(t.Context(), "2026-12-21", "2026-12-27"); err != nil || got != 1 {
		t.Fatalf("%d %v", got, err)
	}
}

func fingerprintOf(c byte) string {
	b := make([]byte, 64)
	for i := range b {
		b[i] = c
	}
	return string(b)
}

func TestOpenUpgradesV2ToV3(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2.db")
	db, err := sqlitedb.Open(t.Context(), path, []string{schemaSQL, schemaV2SQL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openAt(t, path)
	var version int
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatal(version, err)
	}
	if got, err := s.Baselines(t.Context()); err != nil || got != nil {
		t.Fatal(got, err)
	}
}
