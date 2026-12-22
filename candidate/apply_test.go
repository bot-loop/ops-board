package candidate

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

const (
	d1 = "2026-12-21"
	d2 = "2026-12-22"
	d3 = "2026-12-23"
)

var (
	now = time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)
	key = sketch.Key{Service: "orders", Method: "GET", Route: "/orders/{id}"}
)

func evaluation(date string, verdicts map[sketch.Key]rules.Verdict) Evaluation {
	rep := rules.Report{Date: date, Collected: true}
	for k, v := range verdicts {
		rep.Endpoints = append(rep.Endpoints, rules.Endpoint{Key: k, Verdict: v, LevelMS: 300, SlowDays: 8})
	}
	return Evaluation{RuleID: "slow-p50", RuleVersion: "v1", Report: rep}
}

func one(date string, v rules.Verdict) Evaluation {
	return evaluation(date, map[sketch.Key]rules.Verdict{key: v})
}

// known은 asOf에 만든 목록이다. ref가 비면 key가 목록에 없다.
func known(e Evaluation, asOf time.Time, ref string) Evaluation {
	e.Known = &rules.Known{AsOf: asOf, Refs: map[string]string{}}
	if ref != "" {
		e.Known.Refs[rules.EndpointID(key)] = ref
	}
	return e
}

func apply(t *testing.T, s *Store, e Evaluation, at time.Time) []Record {
	t.Helper()
	out, err := s.Apply(t.Context(), e, at)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// only는 저장된 후보가 하나인지 확인하고 돌려준다.
func only(t *testing.T, s *Store) Record {
	t.Helper()
	all, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("후보 %d개: %+v", len(all), all)
	}
	return all[0]
}

func causes(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), "SELECT cause FROM candidate_event ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantCauses(t *testing.T, s *Store, want ...string) {
	t.Helper()
	if got := causes(t, s); !reflect.DeepEqual(got, want) {
		t.Errorf("이력 = %v, want %v", got, want)
	}
}

func TestApplyCreatesOnlySatisfied(t *testing.T) {
	s := newStore(t)
	out := apply(t, s, evaluation(d1, map[sketch.Key]rules.Verdict{
		key:                                     rules.Satisfied,
		{Service: "a", Method: "G", Route: "/"}: rules.NotSatisfied,
		{Service: "b", Method: "G", Route: "/"}: rules.Undecided,
	}), now)
	want := Record{Fingerprint: Fingerprint("slow-p50", key), Key: key, RuleID: "slow-p50", State: StateOpen,
		LevelMS: 300, SlowDays: 8, FirstSeenOn: d1, LastSeenOn: d1, ChangedAt: now}
	if len(out) != 1 || out[0] != want || only(t, s) != want {
		t.Fatalf("out = %+v", out)
	}
	wantCauses(t, s, "rule_satisfied")
}

func TestApplySameCandidateNextDay(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	e := one(d2, rules.Satisfied)
	e.Report.Endpoints[0].LevelMS, e.Report.Endpoints[0].SlowDays = 500, 9
	out := apply(t, s, e, now.Add(24*time.Hour))
	r := only(t, s)
	if len(out) != 1 || out[0] != r || r.FirstSeenOn != d1 || r.LastSeenOn != d2 || r.LevelMS != 500 || r.SlowDays != 9 ||
		r.ReturnCount != 0 || !r.ChangedAt.Equal(now) {
		t.Fatalf("r = %+v", r)
	}
	wantCauses(t, s, "rule_satisfied")
}

func TestApplyKeepsFingerprintAcrossRuleVersion(t *testing.T) {
	s := newStore(t)
	first := apply(t, s, one(d1, rules.Satisfied), now)
	e := one(d2, rules.Satisfied)
	e.RuleVersion = "v2"
	second := apply(t, s, e, now)
	if only(t, s).Fingerprint != first[0].Fingerprint || second[0].Fingerprint != first[0].Fingerprint {
		t.Fatalf("지문이 바뀜: %+v %+v", first, second)
	}
}

func TestApplyReturnedAfterResolved(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	if err := s.MarkIssued(t.Context(), Fingerprint("slow-p50", key), "kim", "issue:1", now); err != nil {
		t.Fatal(err)
	}
	apply(t, s, one(d2, rules.NotSatisfied), now)
	if r := only(t, s); r.State != StateResolved || r.ResolvedOn != d2 || r.IssueRef != "issue:1" || r.ReturnCount != 0 {
		t.Fatalf("r = %+v", r)
	}
	apply(t, s, one(d3, rules.Satisfied), now)
	if r := only(t, s); r.State != StateOpen || r.ReturnCount != 1 || r.ReturnedOn != d3 || r.ResolvedOn != "" ||
		r.IssueRef != "issue:1" || r.FirstSeenOn != d1 {
		t.Fatalf("r = %+v", r)
	}
	wantCauses(t, s, "rule_satisfied", "human", "rule_not_satisfied", "returned")
}

func TestApplySameDateIsIdempotent(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	apply(t, s, one(d2, rules.NotSatisfied), now)
	e := one(d3, rules.Satisfied)
	first := apply(t, s, e, now)
	for range 3 {
		if again := apply(t, s, e, now.Add(time.Hour)); !reflect.DeepEqual(again, first) {
			t.Fatalf("결과가 다름: %+v, %+v", first, again)
		}
	}
	wantCauses(t, s, "rule_satisfied", "rule_not_satisfied", "returned")
}

func TestApplySameDateReversal(t *testing.T) {
	for name, c := range map[string]struct {
		ref  string
		want State
	}{"open": {"", StateOpen}, "issued": {"issue:1", StateIssued}} {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			apply(t, s, one(d1, rules.Satisfied), now)
			if c.ref != "" {
				if err := s.MarkIssued(t.Context(), Fingerprint("slow-p50", key), "kim", c.ref, now); err != nil {
					t.Fatal(err)
				}
			}
			apply(t, s, one(d2, rules.NotSatisfied), now)
			apply(t, s, one(d2, rules.Satisfied), now)
			if r := only(t, s); r.State != c.want || r.ReturnCount != 0 || r.ReturnedOn != "" || r.ResolvedOn != "" {
				t.Fatalf("r = %+v", r)
			}
			if got := causes(t, s); got[len(got)-1] != "reevaluated" {
				t.Errorf("이력 = %v", got)
			}
		})
	}
}

// 되돌아와 open이 된 후보는 앞 이슈의 issue_ref가 남아 있어도 뒤집기 전 상태로 복구한다.
func TestApplySameDateReversalAfterReturn(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	if err := s.MarkIssued(t.Context(), Fingerprint("slow-p50", key), "kim", "issue:1", now); err != nil {
		t.Fatal(err)
	}
	apply(t, s, one(d2, rules.NotSatisfied), now)
	apply(t, s, one(d3, rules.Satisfied), now)
	for range 2 {
		apply(t, s, one(d3, rules.NotSatisfied), now)
		apply(t, s, one(d3, rules.Satisfied), now)
		if r := only(t, s); r.State != StateOpen || r.ReturnCount != 1 || r.ReturnedOn != d3 || r.ResolvedOn != "" ||
			r.IssueRef != "issue:1" {
			t.Fatalf("r = %+v", r)
		}
	}
}

// 사람이 닫은 후보는 그때까지 판정한 날짜를 다시 실행해도 그대로이고, 다음 날짜에 되돌아온다.
func TestApplyRerunAfterHumanResolve(t *testing.T) {
	for name, ref := range map[string]string{"open": "", "issued": "issue:1"} {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			fp := Fingerprint("slow-p50", key)
			apply(t, s, one(d1, rules.Satisfied), now)
			if ref != "" {
				if err := s.MarkIssued(t.Context(), fp, "kim", ref, now); err != nil {
					t.Fatal(err)
				}
			}
			// 사람은 판정 날짜(d1) 다음 날 닫는다.
			if err := s.Resolve(t.Context(), fp, "kim", "고침", now); err != nil {
				t.Fatal(err)
			}
			for _, v := range []rules.Verdict{rules.Satisfied, rules.NotSatisfied, rules.Satisfied} {
				out := apply(t, s, known(one(d1, v), now, ref), now.Add(time.Hour))
				if r := only(t, s); len(out) != 1 || r.State != StateResolved || r.ReturnCount != 0 || r.ReturnedOn != "" ||
					r.ResolvedOn != d1 {
					t.Fatalf("%s: %+v", v, r)
				}
			}
			// 닫은 실행 날짜(d2)와 같은 판정 날짜는 사람이 보지 않은 자료다.
			apply(t, s, one(d2, rules.Satisfied), now.Add(24*time.Hour))
			if r := only(t, s); r.State != StateOpen || r.ReturnCount != 1 || r.ReturnedOn != d2 || r.ResolvedOn != "" {
				t.Fatalf("r = %+v", r)
			}
		})
	}
}

// 앞선 버전이 실행 날짜를 resolved_on에 적은 행은 그 날짜까지의 판정으로 되돌아오지 않는다.
func TestApplyHumanResolvedOnLaterDate(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	if err := s.Resolve(t.Context(), Fingerprint("slow-p50", key), "kim", "고침", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), "UPDATE candidate SET resolved_on = ?", d3); err != nil {
		t.Fatal(err)
	}
	apply(t, s, one(d2, rules.Satisfied), now)
	if r := only(t, s); r.State != StateResolved || r.ReturnCount != 0 || r.ResolvedOn != d3 {
		t.Fatalf("r = %+v", r)
	}
}

func TestApplyUndecidedKeepsOpen(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	out := apply(t, s, one(d2, rules.Undecided), now)
	if r := only(t, s); len(out) != 1 || r.State != StateOpen || r.LastSeenOn != d1 || r.LevelMS != 300 {
		t.Fatalf("r = %+v", r)
	}
}

func TestApplyMissingEndpointKeepsOpen(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	if out := apply(t, s, evaluation(d2, nil), now); len(out) != 0 {
		t.Fatalf("out = %+v", out)
	}
	if r := only(t, s); r.State != StateOpen {
		t.Fatalf("r = %+v", r)
	}
}

func TestApplyOtherRuleUntouched(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d2, rules.Satisfied), now)
	e := one(d1, rules.NotSatisfied)
	e.RuleID = "other"
	// 날짜 비교와 상태 변경은 규칙별이다.
	apply(t, s, e, now)
	if r := only(t, s); r.State != StateOpen {
		t.Fatalf("r = %+v", r)
	}
}

func suppress(t *testing.T, s *Store, until string) {
	t.Helper()
	if err := s.Suppress(t.Context(), Fingerprint("slow-p50", key), "kim", "배치 API", until, now); err != nil {
		t.Fatal(err)
	}
}

func TestApplySuppressedStaysSuppressed(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	suppress(t, s, "2027-03-31")
	for i, v := range []rules.Verdict{rules.Satisfied, rules.NotSatisfied, rules.Satisfied} {
		out := apply(t, s, known(one([]string{d1, d2, d3}[i], v), now, "issue:1"), now)
		if len(out) != 1 || out[0].State != StateSuppressed || out[0].ReturnCount != 0 || out[0].SuppressedBy != "kim" {
			t.Fatalf("%s: %+v", v, out)
		}
	}
}

func TestApplySuppressionExpires(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	suppress(t, s, d2)
	// 끝나는 날짜까지는 거절이다.
	apply(t, s, one(d2, rules.Satisfied), now)
	if r := only(t, s); r.State != StateSuppressed {
		t.Fatalf("r = %+v", r)
	}
	apply(t, s, evaluation(d3, nil), now)
	if r := only(t, s); r.State != StateOpen || r.SuppressedBy != "" || r.SuppressReason != "" || r.SuppressedUntil != "" {
		t.Fatalf("r = %+v", r)
	}
	wantCauses(t, s, "rule_satisfied", "human", "suppression_expired")
}

func TestApplyExpiredSuppressionThenResolved(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	suppress(t, s, d2)
	apply(t, s, one(d3, rules.NotSatisfied), now)
	if r := only(t, s); r.State != StateResolved {
		t.Fatalf("r = %+v", r)
	}
	wantCauses(t, s, "rule_satisfied", "human", "suppression_expired", "rule_not_satisfied")
}

func TestApplyKnownIssue(t *testing.T) {
	s := newStore(t)
	out := apply(t, s, known(one(d1, rules.Satisfied), now, "proposal:1"), now)
	if len(out) != 1 || out[0].State != StateIssued || out[0].IssueRef != "proposal:1" {
		t.Fatalf("out = %+v", out)
	}
	wantCauses(t, s, "rule_satisfied", "known_issue")
}

func TestApplyIssueClosedReopens(t *testing.T) {
	s := newStore(t)
	apply(t, s, known(one(d1, rules.Satisfied), now, "proposal:1"), now)
	// 만족하지 않거나 모르면 닫힌 이슈를 되돌아옴으로 세지 않는다.
	apply(t, s, known(one(d1, rules.Undecided), now.Add(time.Hour), ""), now.Add(time.Hour))
	// 확인하지 않았으면 그대로다.
	apply(t, s, one(d2, rules.Satisfied), now.Add(2*time.Hour))
	if r := only(t, s); r.State != StateIssued {
		t.Fatalf("r = %+v", r)
	}
	apply(t, s, known(one(d2, rules.Satisfied), now.Add(time.Hour), ""), now.Add(2*time.Hour))
	if r := only(t, s); r.State != StateOpen || r.ReturnCount != 1 || r.ReturnedOn != d2 || r.IssueRef != "proposal:1" {
		t.Fatalf("r = %+v", r)
	}
	wantCauses(t, s, "rule_satisfied", "known_issue", "issue_closed")
}

func TestApplyFreshIssueNotReopened(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d1, rules.Satisfied), now)
	if err := s.MarkIssued(t.Context(), Fingerprint("slow-p50", key), "kim", "issue:1", now); err != nil {
		t.Fatal(err)
	}
	// 상태를 바꾸기 전에 만든 목록에는 이 참조가 없을 수 있다.
	for _, asOf := range []time.Time{now.Add(-time.Hour), now} {
		apply(t, s, known(one(d1, rules.Satisfied), asOf, ""), now.Add(time.Hour))
		if r := only(t, s); r.State != StateIssued || r.ReturnCount != 0 {
			t.Fatalf("as_of %s: %+v", asOf, r)
		}
	}
}

func TestApplyRejectsOlderDate(t *testing.T) {
	s := newStore(t)
	apply(t, s, one(d2, rules.Satisfied), now)
	if _, err := s.Apply(t.Context(), one(d1, rules.NotSatisfied), now); !errors.Is(err, ErrStaleDate) {
		t.Fatalf("err = %v", err)
	}
	if r := only(t, s); r.State != StateOpen {
		t.Fatalf("r = %+v", r)
	}
}

func TestApplyRollsBackOnError(t *testing.T) {
	s := newStore(t)
	if _, err := s.db.ExecContext(t.Context(), `CREATE TRIGGER boom BEFORE INSERT ON candidate
		WHEN NEW.service = 'b' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	e := evaluation(d1, nil)
	for _, service := range []string{"a", "b"} {
		e.Report.Endpoints = append(e.Report.Endpoints, rules.Endpoint{
			Key: sketch.Key{Service: service, Method: "GET", Route: "/"}, Verdict: rules.Satisfied})
	}
	if out, err := s.Apply(t.Context(), e, now); err == nil || out != nil {
		t.Fatal(out, err)
	}
	all, err := s.List(t.Context())
	if err != nil || len(all) != 0 || len(causes(t, s)) != 0 {
		t.Fatalf("반영이 남음: %+v %v", all, err)
	}
}
