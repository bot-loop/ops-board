package weekly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/score"
	"github.com/bot-loop/ops-board/sketch"
)

var (
	kst = time.FixedZone("KST", 9*3600)
	// 2026-W51은 12-14(월)부터다. 실행 시각은 그 주가 닫힌 뒤다.
	now    = time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)
	orders = sketch.Key{Service: "orders", Method: "GET", Route: "/orders/{id}"}
	items  = sketch.Key{Service: "items", Method: "GET", Route: "/items"}
)

// load는 현지 month월 day일 hour시 창에 끝난 요청 n건이다.
type load struct {
	key              sketch.Key
	month, day, hour int
	n, ms            int
}

// 앞 구간은 두 시간대의 건수가 달라, 병합한 p50(900)과 시간별 p50의 평균(500)이 갈린다.
// 뒤 구간은 병합하면 200이고 평균은 1100이다. 업무 시간 밖과 닫기 전의 요청은 어느 쪽에도 들지 않는다.
func traffic(k sketch.Key) []load {
	return []load{
		{k, 11, 24, 10, 300, 900}, {k, 11, 25, 11, 100, 100}, {k, 11, 24, 20, 1000, 5000},
		{k, 12, 3, 9, 1000, 5000},
		{k, 12, 8, 10, 300, 200}, {k, 12, 9, 11, 100, 2000}, {k, 12, 9, 22, 1000, 5000},
	}
}

func testStore(t *testing.T, loads ...load) *sketch.Store {
	t.Helper()
	s, err := sketch.Open(t.Context(), filepath.Join(t.TempDir(), "s.db"), sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	var doc strings.Builder
	id := 0
	for _, l := range loads {
		end := time.Date(2026, time.Month(l.month), l.day, l.hour, 1, 0, 0, kst)
		var spans []string
		for range l.n {
			id++
			spans = append(spans, fmt.Sprintf(`{"traceId":"t","spanId":"%d","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
				`"attributes":[{"key":"http.request.method","value":{"stringValue":%q}},{"key":"http.route","value":{"stringValue":%q}}]}`,
				id, end.Add(-time.Duration(l.ms)*time.Millisecond).UnixNano(), end.UnixNano(), l.key.Method, l.key.Route))
		}
		fmt.Fprintf(&doc, `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":%q}}]},"scopeSpans":[{"spans":[%s]}]}]}`+"\n",
			l.key.Service, strings.Join(spans, ","))
	}
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(doc.String()), now); err != nil {
		t.Fatal(err)
	}
	return s
}

func fp(c string) string { return strings.Repeat(c, 64) }

func slowCandidate(c string, k sketch.Key, firstSeen string) candidate.Record {
	return candidate.Record{Fingerprint: fp(c), Key: k, FirstSeenOn: firstSeen}
}

func date(month time.Month, day, hour int) time.Time {
	return time.Date(2026, month, day, hour, 0, 0, 0, time.UTC)
}

func issue(c, ref string, created, closed time.Time) rules.Issue {
	return rules.Issue{Ref: ref, DedupeKey: fp(c), CreatedAt: created, ClosedAt: closed}
}

func loadRule[T any](t *testing.T, path string, load func(r *os.File) (T, error)) T {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	v, err := load(f)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// input은 W51의 고정 자료다. a는 개선된 것, b는 닫힌 지 얼마 안 된 것, c는 로그 후보,
// d는 그 주의 새 후보, e는 이슈가 없는 앞 주 후보다.
func input(t *testing.T) Input {
	t.Helper()
	in := Input{
		Week: "2026-W51",
		Rule: loadRule(t, "../rules/report.yaml", func(f *os.File) (rules.Weekly, error) { return rules.LoadWeekly(f) }),
		Slow: loadRule(t, "../rules/slow.yaml", func(f *os.File) (rules.Slow, error) { return rules.LoadSlow(f) }),
		Candidates: []candidate.Record{
			slowCandidate("a", orders, "2026-12-01"),
			slowCandidate("b", items, "2026-12-02"),
			{Fingerprint: fp("c"), Kind: candidate.KindLogError, Key: sketch.Key{Service: "api"}, FirstSeenOn: "2026-11-30"},
			slowCandidate("d", sketch.Key{Service: "new", Method: "GET", Route: "/x"}, "2026-12-15"),
			slowCandidate("e", sketch.Key{Service: "old", Method: "GET", Route: "/y"}, "2026-12-04"),
		},
		Issues: rules.Issues{AsOf: now, List: []rules.Issue{
			issue("a", "o/r#1", date(12, 1, 1), date(12, 3, 1)),
			// 같은 지문의 나중 이슈는 쓰지 않는다.
			issue("a", "o/r#9", date(12, 5, 1), date(12, 6, 1)),
			issue("b", "o/r#2", date(12, 2, 1), date(12, 10, 1)),
			issue("c", "o/r#3", date(12, 15, 1), date(12, 16, 1)),
			issue("z", "o/r#4", date(12, 1, 1), time.Time{}),
		}},
		Returned:           1,
		Alerts:             alert.PeriodStats{Page: 1, Ticket: 2, Notified: 3, Voted: 1},
		EmptyBusinessHours: 4,
		Closed:             now.Add(-time.Hour),
		RetainedAfter:      now.Add(-sketch.DefaultConfig().Retention),
	}
	var err error
	if in.From, in.To, err = in.Rule.Week(in.Week, in.Closed); err != nil {
		t.Fatal(err)
	}
	return in
}

func build(t *testing.T, r Reader, in Input) Result {
	t.Helper()
	got, err := Build(t.Context(), r, in)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func fixtureStore(t *testing.T) *sketch.Store {
	t.Helper()
	return testStore(t, append(traffic(orders), traffic(items)...)...)
}

func TestReportGolden(t *testing.T) {
	got := build(t, fixtureStore(t), input(t))
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(struct {
		Output    Output
		Baselines []candidate.Baseline
		Scores    []score.Score
	}{got.Output, got.Baselines, got.Scores}); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/report.json")
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != string(want) {
		t.Errorf("got:\n%s", buf.String())
	}
}

func reason(out Output, c string) string {
	for _, p := range out.Pending {
		if p.Fingerprint == fp(c) {
			return p.Reason
		}
	}
	return ""
}

func close1(got, want float64) bool { return math.Abs(got-want) <= 0.02*math.Abs(want) }

func TestP50Delta(t *testing.T) {
	s := fixtureStore(t)
	t.Run("improved_is_negative", func(t *testing.T) {
		out := build(t, s, input(t)).Output
		if len(out.Improvements) != 1 || !close1(out.Improvements[0].DeltaMS, -700) {
			t.Fatalf("%+v", out.Improvements)
		}
	})
	t.Run("too_early", func(t *testing.T) {
		out := build(t, s, input(t)).Output
		if got := reason(out, "b"); got != TooEarly {
			t.Fatalf("%q %+v", got, out)
		}
	})
	t.Run("few_requests", func(t *testing.T) {
		in := input(t)
		in.Rule.MinRequests = 401
		out := build(t, s, in).Output
		if reason(out, "a") != FewRequests || len(out.Improvements) != 0 {
			t.Fatalf("%+v", out)
		}
		in.Rule.MinRequests = 400
		if out := build(t, s, in).Output; len(out.Improvements) != 1 {
			t.Fatalf("%+v", out)
		}
	})
	// 앞뒤 구간은 각각 400건이다. 한 건을 더한 쪽만 401건이 되어 다른 쪽만 하한에 모자란다.
	for name, extra := range map[string]load{
		"few_requests_before_only": {orders, 12, 8, 10, 1, 200},  // 앞 400, 뒤 401
		"few_requests_after_only":  {orders, 11, 25, 11, 1, 100}, // 앞 401, 뒤 400
	} {
		t.Run(name, func(t *testing.T) {
			in := input(t)
			in.Rule.MinRequests = 401
			got := build(t, testStore(t, append(traffic(orders), extra)...), in)
			if reason(got.Output, "a") != FewRequests || len(got.Output.Improvements) != 0 {
				t.Fatalf("%+v", got.Output)
			}
		})
	}
	t.Run("closed_after_week", func(t *testing.T) {
		in := input(t)
		for name, closed := range map[string]time.Time{"at_end": in.To, "later": in.To.Add(time.Hour)} {
			in.Issues.List = []rules.Issue{issue("a", "o/r#1", date(12, 1, 1), closed)}
			out := build(t, s, in).Output
			if len(out.Improvements) != 0 || len(out.Pending) != 0 {
				t.Errorf("%s: %+v", name, out)
			}
		}
		in.Issues.List = []rules.Issue{issue("a", "o/r#1", date(12, 1, 1), in.To.Add(-time.Second))}
		if out := build(t, s, in).Output; reason(out, "a") != TooEarly {
			t.Errorf("before_end: %+v", out)
		}
	})
	t.Run("not_applicable", func(t *testing.T) {
		if got := reason(build(t, s, input(t)).Output, "c"); got != NotApplicable {
			t.Fatal(got)
		}
	})
	t.Run("no_baseline", func(t *testing.T) {
		in := input(t)
		in.RetainedAfter = date(11, 25, 0)
		if got := build(t, s, in); reason(got.Output, "a") != NoBaseline || len(got.Baselines) != 0 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("after_expired", func(t *testing.T) {
		in := input(t)
		stored := build(t, s, in).Baselines
		in.Baselines, in.RetainedAfter = stored, date(12, 5, 0)
		if got := build(t, s, in).Output; reason(got, "a") != AfterExpired {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("reported_in_one_week", func(t *testing.T) {
		in := input(t)
		// 비교 구간이 앞 주에 끝난 이슈는 이 주의 보고에 없다.
		in.Issues.List = []rules.Issue{issue("a", "o/r#1", date(11, 20, 1), date(11, 29, 1))}
		out := build(t, s, in).Output
		if len(out.Improvements) != 0 || len(out.Pending) != 0 {
			t.Fatalf("%+v", out)
		}
	})
}

func TestP50DeltaUsesMergedSketch(t *testing.T) {
	out := build(t, fixtureStore(t), input(t)).Output
	got := out.Improvements[0]
	if !close1(got.BeforeMS, 900) || !close1(got.AfterMS, 200) {
		t.Fatalf("%+v", got)
	}
}

func TestReportRejectsStaleIssues(t *testing.T) {
	in := input(t)
	in.Issues.AsOf = in.To.Add(-time.Second)
	if _, err := Build(t.Context(), fixtureStore(t), in); !errors.Is(err, ErrStaleIssues) {
		t.Fatal(err)
	}
	in.Issues.AsOf = in.To
	build(t, fixtureStore(t), in)
}

func TestConversionUsesLaggedCohort(t *testing.T) {
	s := fixtureStore(t)
	got := build(t, s, input(t)).Output.Conversion
	if got.CohortWeek != "2026-W49" || got.Candidates != 4 || got.Converted != 3 || *got.Ratio != 0.75 {
		t.Fatalf("%+v", got)
	}
	in := input(t)
	in.Rule.ConversionLagWeeks = 0
	got = build(t, s, in).Output.Conversion
	if got.CohortWeek != "2026-W51" || got.Candidates != 1 || got.Converted != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestReportZeroDenominator(t *testing.T) {
	in := input(t)
	in.Candidates, in.Issues.List, in.Returned, in.Alerts = nil, nil, 0, alert.PeriodStats{}
	got := build(t, testStore(t), in)
	b, err := json.Marshal(got.Output)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"returned_ratio":null`, `"ratio":null`, `"voted_ratio":null`, `"improvements":[]`, `"pending":[]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s 없음: %s", want, b)
		}
	}
}

func scoreOf(t *testing.T, r Result, name, c string) score.Score {
	t.Helper()
	for _, s := range r.Scores {
		if s.Name == name && s.Subject == "candidate:"+fp(c) {
			return s
		}
	}
	t.Fatalf("%s %s 없음: %+v", name, c, r.Scores)
	return score.Score{}
}

func TestIssueCreatedOverwritesFalse(t *testing.T) {
	s := fixtureStore(t)
	before := scoreOf(t, build(t, s, input(t)), "issue_created", "e")
	if before.Value != 0 || before.At != "2026-12-04T00:00:00Z" {
		t.Fatalf("%+v", before)
	}
	// 다음 주에 이슈가 생긴다.
	in := input(t)
	in.Week, in.Closed = "2026-W52", date(12, 29, 0)
	var err error
	if in.From, in.To, err = in.Rule.Week(in.Week, in.Closed); err != nil {
		t.Fatal(err)
	}
	in.Issues = rules.Issues{AsOf: in.To, List: []rules.Issue{issue("e", "o/r#5", date(12, 22, 1), time.Time{})}}
	after := scoreOf(t, build(t, s, in), "issue_created", "e")
	if after.Value != 1 || after.ID != before.ID || after.At != before.At {
		t.Fatalf("%+v %+v", before, after)
	}
}

// 보고 주 뒤에 나온 후보가 저장소에 있어도 지난 주의 결과는 같다.
func TestReportIgnoresLaterCandidates(t *testing.T) {
	s := fixtureStore(t)
	want := build(t, s, input(t)).Output
	in := input(t)
	in.Candidates = append(in.Candidates, slowCandidate("z", sketch.Key{Service: "later"}, "2026-12-21"))
	got := build(t, s, in).Output
	if got.Unmatched != want.Unmatched || got.Candidates.New != want.Candidates.New {
		t.Fatalf("%+v", got)
	}
}

// 같은 주를 후보와 이슈가 늘어난 상태로 다시 실행해도 unmatched는 같다.
func TestReportRerunKeepsUnmatched(t *testing.T) {
	s := fixtureStore(t)
	in := input(t)
	if got := build(t, s, in).Output.Unmatched; got != 1 {
		t.Fatal(got)
	}
	in.Candidates = append(in.Candidates, slowCandidate("f", sketch.Key{Service: "later"}, "2026-12-22"))
	in.Issues.AsOf = date(12, 29, 0)
	in.Issues.List = append(in.Issues.List,
		issue("f", "o/r#6", date(12, 22, 1), time.Time{}),
		// 보고 주의 끝 정각부터는 그 주의 이슈가 아니다. 후보가 없어도 세지 않는다.
		issue("y", "o/r#7", in.To, time.Time{}))
	if got := build(t, s, in).Output.Unmatched; got != 1 {
		t.Fatal(got)
	}
	in.Issues.List = append(in.Issues.List, issue("x", "o/r#8", in.To.Add(-time.Second), time.Time{}))
	if got := build(t, s, in).Output.Unmatched; got != 2 {
		t.Fatal(got)
	}
}

// 요청 0건 기준값은 저장하지 않고, 이미 저장된 0건 값은 다시 계산한다.
func TestReportZeroRequestBaseline(t *testing.T) {
	in := input(t)
	in.Issues.List = []rules.Issue{issue("a", "o/r#1", date(12, 1, 1), date(12, 3, 1))}
	got := build(t, testStore(t), in)
	if reason(got.Output, "a") != FewRequests || len(got.Baselines) != 0 {
		t.Fatalf("%+v", got)
	}
	in.Baselines = []candidate.Baseline{{Fingerprint: fp("a"), Ref: "o/r#1", CreatedAt: date(12, 1, 1), Days: 14}}
	got = build(t, fixtureStore(t), in)
	if len(got.Output.Improvements) != 1 || len(got.Baselines) != 1 || got.Baselines[0].Requests != 400 {
		t.Fatalf("%+v", got)
	}
}

type failingReader struct{ err error }

func (f failingReader) MergedRanges(context.Context, []sketch.Range) ([]sketch.Aggregate, error) {
	return nil, f.err
}

func TestBuildReturnsReadErrors(t *testing.T) {
	boom := errors.New("boom")
	if _, err := Build(t.Context(), failingReader{boom}, input(t)); !errors.Is(err, boom) {
		t.Fatal(err)
	}
}
