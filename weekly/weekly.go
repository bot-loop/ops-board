// Package weekly는 한 주의 후보, 알림, 이슈에서 전환율과 p50 개선량을 계산한다. 저장소를 열거나 쓰지 않는다.
// 계약은 docs/design/v0.2.md의 #13 절에 있다.
package weekly

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/score"
	"github.com/bot-loop/ops-board/sketch"
)

const schema = "ops-board.weekly_report.v1"

// p50_delta_ms를 내지 않는 이유다.
const (
	TooEarly      = "too_early"      // 닫힌 뒤 compare_days가 지나지 않음
	FewRequests   = "few_requests"   // 어느 한쪽의 요청이 min_requests보다 적음
	NoBaseline    = "no_baseline"    // 기준값을 보관 기간 안에 저장하지 못함
	AfterExpired  = "after_expired"  // 닫힌 뒤 구간의 집계가 보관 기간을 지남
	NotApplicable = "not_applicable" // 로그 후보
)

// ErrStaleIssues는 as_of가 보고 주의 끝보다 이른 이슈 목록이다.
var ErrStaleIssues = errors.New("weekly: issues의 as_of가 보고 주의 끝보다 이름")

// Reader는 *sketch.Store가 만족한다.
type Reader interface {
	MergedRanges(ctx context.Context, ranges []sketch.Range) ([]sketch.Aggregate, error)
}

// Input은 보고 하나에 필요한 값이다.
type Input struct {
	Week     string
	From, To time.Time // 보고 주의 [From, To). 규칙 시간대
	Rule     rules.Weekly
	Slow     rules.Slow // 업무 요일과 시간대
	Issues   rules.Issues

	Candidates []candidate.Record
	Baselines  []candidate.Baseline // 앞선 보고가 저장한 것
	Returned   int                  // 그 주에 되돌아온 후보
	Alerts     alert.PeriodStats

	EmptyBusinessHours int
	Closed             time.Time // 마지막으로 닫힌 시각
	RetainedAfter      time.Time // 이 시각까지 끝난 창은 지워졌을 수 있음
}

// Output은 ops-board.weekly_report.v1이다. 사람 id를 담는 칸이 없다.
type Output struct {
	Schema       string        `json:"schema"`
	Week         string        `json:"week"`
	Collect      Collect       `json:"collect"`
	Candidates   Candidates    `json:"candidates"`
	Conversion   Conversion    `json:"conversion"`
	Improvements []Improvement `json:"improvements"`
	Pending      []Pending     `json:"pending"`
	Alerts       Alerts        `json:"alerts"`
	Unmatched    int           `json:"unmatched"`
}

type Collect struct {
	EmptyBusinessHours int `json:"empty_business_hours"`
}

type Candidates struct {
	New           int            `json:"new"`
	Returned      int            `json:"returned"`
	ReturnedRatio *float64       `json:"returned_ratio"`
	ByKind        map[string]int `json:"by_kind"` // 새 후보의 종류별 수
}

type Conversion struct {
	CohortWeek string   `json:"cohort_week"`
	Candidates int      `json:"candidates"`
	Converted  int      `json:"converted"`
	Ratio      *float64 `json:"ratio"`
}

type Improvement struct {
	Fingerprint string  `json:"fingerprint"`
	Ref         string  `json:"ref"`
	BeforeMS    float64 `json:"before_ms"`
	AfterMS     float64 `json:"after_ms"`
	DeltaMS     float64 `json:"delta_ms"` // 뒤 - 앞. 음수가 개선
}

type Pending struct {
	Fingerprint string `json:"fingerprint"`
	Reason      string `json:"reason"`
}

type Alerts struct {
	Page       int      `json:"page"`
	Ticket     int      `json:"ticket"`
	VotedRatio *float64 `json:"voted_ratio"`
}

// Result는 보고와, 호출한 쪽이 저장할 기준값과 Score다.
type Result struct {
	Output    Output
	Baselines []candidate.Baseline // 이번에 처음 계산한 것
	Scores    []score.Score
}

type builder struct {
	in     Input
	r      Reader
	res    Result
	stored map[[2]string]candidate.Baseline // 지문, 참조
}

// Build는 in의 주를 계산한다. 같은 값을 주면 같은 결과와 같은 Score id가 나온다.
func Build(ctx context.Context, r Reader, in Input) (Result, error) {
	if in.Issues.AsOf.Before(in.To) {
		return Result{}, fmt.Errorf("%w: as_of %s, 끝 %s", ErrStaleIssues,
			in.Issues.AsOf.UTC().Format(time.RFC3339), in.To.UTC().Format(time.RFC3339))
	}
	b := builder{in: in, r: r, stored: map[[2]string]candidate.Baseline{}}
	for _, s := range in.Baselines {
		// 요청 0건 값은 빈 저장소로 돌린 결과일 수 있어 기준값으로 쓰지 않고 다시 계산한다.
		if s.Requests == 0 {
			continue
		}
		b.stored[[2]string{s.Fingerprint, s.Ref}] = s
	}

	monday, sunday := weekDates(in.From)
	cohortFrom := in.From.AddDate(0, 0, -7*in.Rule.ConversionLagWeeks)
	cohortMonday, cohortSunday := weekDates(cohortFrom)
	year, week := cohortFrom.ISOWeek()

	// 보고 주 뒤에 나온 후보는 빼서, 지난 주를 다시 실행해도 결과가 같게 한다.
	known := map[string]candidate.Record{}
	for _, c := range in.Candidates {
		if c.FirstSeenOn <= sunday {
			known[c.Fingerprint] = c
		}
	}
	// 지문마다 만든 시각이 가장 이른 이슈를 쓴다.
	issues := map[string]rules.Issue{}
	out := Output{
		Schema: schema, Week: in.Week, Collect: Collect{EmptyBusinessHours: in.EmptyBusinessHours},
		Candidates:   Candidates{Returned: in.Returned, ByKind: map[string]int{}},
		Conversion:   Conversion{CohortWeek: fmt.Sprintf("%04d-W%02d", year, week)},
		Improvements: []Improvement{}, Pending: []Pending{},
		Alerts: Alerts{Page: in.Alerts.Page, Ticket: in.Alerts.Ticket, VotedRatio: ratio(in.Alerts.Voted, in.Alerts.Notified)},
	}
	for _, i := range in.Issues.List {
		if _, ok := known[i.DedupeKey]; !ok {
			// 보고 주의 끝부터 만든 이슈는 세지 않아, 뒤에 늘어난 후보와 이슈가 지난 주의 값을 바꾸지 않는다.
			if i.CreatedAt.Before(in.To) {
				out.Unmatched++
			}
			continue
		}
		first, ok := issues[i.DedupeKey]
		if !ok || cmp.Or(i.CreatedAt.Compare(first.CreatedAt), cmp.Compare(i.Ref, first.Ref)) < 0 {
			issues[i.DedupeKey] = i
		}
	}

	created := map[string]float64{} // 지문 → issue_created 값
	for _, fp := range slices.Sorted(maps.Keys(known)) {
		c := known[fp]
		issue, issued := issues[fp]
		issued = issued && issue.CreatedAt.Before(in.To)
		if c.FirstSeenOn >= monday {
			name, err := c.Kind.MarshalText()
			if err != nil {
				return Result{}, fmt.Errorf("weekly: 후보 종류: %w", err)
			}
			out.Candidates.New++
			out.Candidates.ByKind[string(name)]++
		}
		if issued && !issue.CreatedAt.Before(in.From) {
			created[fp] = 1
		}
		if c.FirstSeenOn >= cohortMonday && c.FirstSeenOn <= cohortSunday {
			out.Conversion.Candidates++
			created[fp] = 0
			if issued {
				out.Conversion.Converted++
				created[fp] = 1
			}
		}
	}
	out.Candidates.ReturnedRatio = ratio(out.Candidates.Returned, out.Candidates.New+out.Candidates.Returned)
	out.Conversion.Ratio = ratio(out.Conversion.Converted, out.Conversion.Candidates)
	for _, fp := range slices.Sorted(maps.Keys(created)) {
		b.score("issue_created", "BOOLEAN", fp, created[fp], known[fp].FirstSeenOn+"T00:00:00Z")
	}

	b.res.Output = out
	for _, fp := range slices.Sorted(maps.Keys(issues)) {
		if err := b.compare(ctx, known[fp], issues[fp]); err != nil {
			return Result{}, err
		}
	}
	return b.res, nil
}

// compare는 이슈 하나의 기준값을 남기고, 닫힌 이슈는 개선량이나 내지 않는 이유를 적는다.
func (b *builder) compare(ctx context.Context, c candidate.Record, issue rules.Issue) error {
	slow := c.Kind == candidate.KindSlow
	var base candidate.Baseline
	var saved bool
	if slow {
		var err error
		if base, saved, err = b.baseline(ctx, c, issue); err != nil {
			return err
		}
	}
	// 열려 있거나 보고 주가 끝난 뒤에 닫힌 이슈다.
	if issue.ClosedAt.IsZero() || !issue.ClosedAt.Before(b.in.To) {
		return nil
	}
	end := issue.ClosedAt.Add(time.Duration(b.in.Rule.CompareDays) * 24 * time.Hour)
	// 구간이 앞 주에 끝난 것은 그 주의 보고에 있다.
	if !end.After(b.in.From) {
		return nil
	}
	pending := func(reason string) {
		b.res.Output.Pending = append(b.res.Output.Pending, Pending{Fingerprint: c.Fingerprint, Reason: reason})
	}
	switch {
	case !slow:
		pending(NotApplicable)
		return nil
	case end.After(b.in.To):
		pending(TooEarly)
		return nil
	case !saved:
		pending(NoBaseline)
		return nil
	}
	ranges, err := b.in.Slow.BusinessRanges(issue.ClosedAt, end)
	if err != nil {
		return err
	}
	if b.expired(ranges) {
		pending(AfterExpired)
		return nil
	}
	after, err := b.merged(ctx, ranges, c.Key)
	if err != nil {
		return err
	}
	if base.Requests < b.in.Rule.MinRequests || after.Requests < b.in.Rule.MinRequests || base.P50MS == nil {
		pending(FewRequests)
		return nil
	}
	delta := round3(after.P50 - *base.P50MS)
	b.res.Output.Improvements = append(b.res.Output.Improvements, Improvement{Fingerprint: c.Fingerprint, Ref: issue.Ref,
		BeforeMS: round3(*base.P50MS), AfterMS: round3(after.P50), DeltaMS: delta})
	b.score("p50_delta_ms", "NUMERIC", c.Fingerprint, delta, end.UTC().Format(time.RFC3339))
	return nil
}

// baseline은 저장한 기준값을 돌려주고, 없으면 구간이 닫혔고 보관 기간 안일 때 계산한다.
// 요청이 0건인 값은 이번 보고에만 쓰고 저장할 목록에 넣지 않는다.
func (b *builder) baseline(ctx context.Context, c candidate.Record, issue rules.Issue) (candidate.Baseline, bool, error) {
	if s, ok := b.stored[[2]string{c.Fingerprint, issue.Ref}]; ok {
		return s, true, nil
	}
	if issue.CreatedAt.After(b.in.Closed) {
		return candidate.Baseline{}, false, nil
	}
	days := b.in.Rule.IssueBaseline.Days
	ranges, err := b.in.Slow.BusinessRanges(issue.CreatedAt.Add(-time.Duration(days)*24*time.Hour), issue.CreatedAt)
	if err != nil || b.expired(ranges) {
		return candidate.Baseline{}, false, err
	}
	a, err := b.merged(ctx, ranges, c.Key)
	if err != nil {
		return candidate.Baseline{}, false, err
	}
	out := candidate.Baseline{Fingerprint: c.Fingerprint, Ref: issue.Ref, CreatedAt: issue.CreatedAt, Requests: a.Requests, Days: days}
	if a.Requests > 0 {
		out.P50MS = &a.P50
		b.res.Baselines = append(b.res.Baselines, out)
	}
	return out, true, nil
}

// expired는 구간의 앞부분이 이미 지워졌을 수 있는지 본다. 남은 자료만으로 낸 값은 다른 구간의 값이다.
func (b *builder) expired(ranges []sketch.Range) bool {
	return len(ranges) > 0 && !ranges[0].From.Add(time.Hour).After(b.in.RetainedAfter)
}

// merged는 ranges 전체를 병합한 key의 값이다. 시간별 p50의 평균이 아니다.
func (b *builder) merged(ctx context.Context, ranges []sketch.Range, key sketch.Key) (sketch.Aggregate, error) {
	all, err := b.r.MergedRanges(ctx, ranges)
	if err != nil {
		return sketch.Aggregate{}, err
	}
	for _, a := range all {
		if a.Key == key {
			return a, nil
		}
	}
	return sketch.Aggregate{Key: key}, nil
}

func (b *builder) score(name, dataType, fingerprint string, value float64, at string) {
	subject := "candidate:" + fingerprint
	b.res.Scores = append(b.res.Scores, score.Score{ID: score.ID(name, subject, ""), Name: name, DataType: dataType,
		Value: value, Subject: subject, At: at})
}

// weekDates는 from에서 시작하는 주의 첫날과 마지막 날이다.
func weekDates(from time.Time) (monday, sunday string) {
	return from.Format(time.DateOnly), from.AddDate(0, 0, 6).Format(time.DateOnly)
}

// ratio는 분모가 0이면 nil이다.
func ratio(n, of int) *float64 {
	if of == 0 {
		return nil
	}
	v := float64(n) / float64(of)
	return &v
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
