// Package card는 알림 하나의 초동 카드를 만든다. 증거만 담고 원인 문장을 만들지 않으며 모델을 부르지 않는다.
// 계약은 docs/design/v0.2.md의 #21 절에 있다.
package card

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/metrics"
	"github.com/bot-loop/ops-board/rules"
)

const (
	schema = "ops-board.alert_card.v1"
	// compareWindow는 알림 시각에서 끝나는 비교 창의 길이다.
	compareWindow = time.Hour
	maxDeploys    = 5
)

// Status는 항목 하나의 조회 결과다.
type Status string

const (
	OK            Status = "ok"
	Empty         Status = "empty"  // 조회는 됐고 결과가 없음
	Failed        Status = "failed" // Reason에 조회 실패의 코드
	NotConfigured Status = "not_configured"
)

// 받는 쪽이 문구를 고르는 코드다.
const (
	// noteSearched는 대표 trace가 검색된 것 중에서 긴 순이라는 뜻이다. 가장 느린 요청이라는 보장이 없다.
	noteSearched = "among_searched"
	// noteRollback은 롤백이 옛 ReplicaSet을 다시 늘려 생성 시각으로는 보이지 않는다는 뜻이다.
	noteRollback = "rollback_not_shown"
)

// State는 모든 항목이 함께 갖는 상태다.
type State struct {
	Status Status `json:"status"`
	Reason string `json:"reason,omitempty"` // failed에만
}

// Ratio는 요청 수와 나쁜 요청 비율이다. 요청 수는 increase의 추정값을 반올림한 것이다.
// 요청이 없거나 나쁜 요청 수를 모르면 BadRatio는 null이다.
type Ratio struct {
	Requests int64    `json:"requests"`
	BadRatio *float64 `json:"bad_ratio"`
}

// Point는 step 하나의 값이다.
type Point struct {
	At string `json:"at"`
	Ratio
}

// Series는 요청 수와 나쁜 요청 비율의 시계열이다.
type Series struct {
	State
	Step   string  `json:"step,omitempty"`
	Points []Point `json:"points,omitempty"`
}

// Trace는 대표 trace 하나다.
type Trace struct {
	TraceID    string  `json:"trace_id"`
	DurationMS float64 `json:"duration_ms"`
}

// Traces는 검색된 것 중 긴 순의 표본이다.
type Traces struct {
	State
	Matches []Trace `json:"matches,omitempty"`
	Note    string  `json:"note,omitempty"`
}

// Compare는 알림 시각까지 1시간과 compare_offset 전의 같은 창이다. 자료가 없는 쪽은 빠진다.
type Compare struct {
	State
	Now    *Ratio `json:"now,omitempty"`
	Before *Ratio `json:"before,omitempty"`
}

// ReplicaSet은 배포 하나다.
type ReplicaSet struct {
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

// Deploys는 최근에 생긴 ReplicaSet이다.
type Deploys struct {
	State
	ReplicaSets []ReplicaSet `json:"replicasets,omitempty"`
	Note        string       `json:"note"`
}

// Pods는 배포에 속한 파드의 상태다. 수는 ok일 때만 있다.
type Pods struct {
	State
	Ready    *int             `json:"ready,omitempty"`
	Total    *int             `json:"total,omitempty"`
	Restarts *int64           `json:"restarts,omitempty"`
	Waiting  map[string]int64 `json:"waiting,omitempty"` // 대기 이유별 컨테이너 수
}

// Items는 언제나 모두 있는 다섯 항목이다.
type Items struct {
	Series  Series  `json:"series"`
	Traces  Traces  `json:"traces"`
	Compare Compare `json:"compare"`
	Deploys Deploys `json:"deploys"`
	Pods    Pods    `json:"pods"`
}

// States는 다섯 항목의 상태를 출력 순서로 돌려준다.
func (i Items) States() []State {
	return []State{i.Series.State, i.Traces.State, i.Compare.State, i.Deploys.State, i.Pods.State}
}

// Card는 알림 하나의 초동 카드다. 문자열에는 외부 입력이 섞이므로 그리는 쪽이 이스케이프해야 한다.
type Card struct {
	Schema      string         `json:"schema"`
	Fingerprint string         `json:"fingerprint"`
	Occurrence  int            `json:"occurrence"`
	RuleID      string         `json:"rule_id"`
	Subject     string         `json:"subject"`
	Service     string         `json:"service"`
	Severity    alert.Severity `json:"severity"`
	Code        string         `json:"code"`
	FiredAt     string         `json:"fired_at"`
	BuiltAt     string         `json:"built_at"`
	Items       Items          `json:"items"`
}

// TraceFinder는 *evidence.Tempo가 만족한다.
type TraceFinder interface {
	ServiceTraces(ctx context.Context, q evidence.ServiceQuery) ([]evidence.Match, error)
}

// Sources는 조회하는 곳이다. nil인 곳의 항목은 not_configured다.
type Sources struct {
	Metrics metrics.Querier
	Traces  TraceFinder
}

// Build는 o의 카드를 만든다. 항목의 조회 실패는 그 항목에 남기고 나머지를 계속 조회한다.
// o가 burn의 SLO가 아니거나 rule에 대상이 없으면 다섯 항목 모두 not_configured다.
func Build(ctx context.Context, src Sources, rule rules.Card, burn rules.Burn, o alert.Occurrence, now time.Time) Card {
	off := State{Status: NotConfigured}
	c := Card{
		Schema: schema, Fingerprint: o.Fingerprint, Occurrence: o.Number, RuleID: o.RuleID, Subject: o.Subject,
		Service: o.Service, Severity: o.Severity, Code: o.Code, FiredAt: stamp(o.FiredAt), BuiltAt: stamp(now),
		Items: Items{
			Series: Series{State: off}, Traces: Traces{State: off}, Compare: Compare{State: off},
			Deploys: Deploys{State: off, Note: noteRollback}, Pods: Pods{State: off},
		},
	}
	target := slices.IndexFunc(rule.Targets, func(t rules.CardTarget) bool { return t.SLO == o.Subject })
	slo := slices.IndexFunc(burn.SLOs, func(s rules.SLO) bool { return s.ID == o.Subject })
	if o.RuleID != burn.ID || target < 0 || slo < 0 {
		return c
	}
	t, s := rule.Targets[target], burn.SLOs[slo]

	if src.Metrics != nil {
		c.Items.Series = series(ctx, src.Metrics, rule, s, o.FiredAt, now)
	}
	if src.Traces != nil {
		c.Items.Traces = traces(ctx, src.Traces, rule, t, s.Service, o.FiredAt, now)
	}
	if src.Metrics != nil {
		c.Items.Compare = compare(ctx, src.Metrics, rule, s, o.FiredAt)
		if t.Deployment != "" {
			c.Items.Deploys = deploys(ctx, src.Metrics, rule, t, o.FiredAt, now)
			c.Items.Pods = pods(ctx, src.Metrics, rule, t, now)
		}
	}
	return c
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// failure는 조회 오류를 failed 상태로 바꾼다. 조회 코드가 아닌 오류는 응답의 모양이 다른 것이다.
func failure(err error) State {
	reason := "bad_response"
	var backend *evidence.BackendError
	if errors.As(err, &backend) {
		reason = backend.Reason
	}
	return State{Status: Failed, Reason: reason}
}

// badSelector는 good이나 errors 가운데 규칙에 있는 것이다.
func badSelector(s rules.SLO) metrics.Selector {
	if s.Good != nil {
		return *s.Good
	}
	return *s.Errors
}

// ratio는 전체 수와 good이나 errors의 수로 비율을 만든다. 판정은 rules.EvaluateBurn과 같다.
// errors의 시계열이 없으면 오류 0건이고, good의 시계열이 없으면 모르는 것이다.
func ratio(s rules.SLO, total, other float64, found bool) Ratio {
	r := Ratio{Requests: int64(math.Round(total))}
	if total == 0 || (s.Good != nil && !found) {
		return r
	}
	bad := other
	if s.Good != nil {
		bad = max(0, total-other)
	}
	v := bad / total
	r.BadRatio = &v
	return r
}

// one은 sum(...) 결과의 점들이다. 시계열이 없으면 nil이다.
func one(found []metrics.Series) ([]metrics.Point, error) {
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return found[0].Points, nil
	}
	return nil, errors.New("card: sum의 결과가 시계열 여러 개")
}

func series(ctx context.Context, q metrics.Querier, rule rules.Card, s rules.SLO, fired, now time.Time) Series {
	get := func(sel metrics.Selector) ([]metrics.Point, error) {
		found, err := q.Range(ctx, metrics.Increase(sel, rule.Step), fired.Add(-rule.Range), now, rule.Step)
		if err != nil {
			return nil, err
		}
		return one(found)
	}
	total, err := get(s.Total)
	if err != nil {
		return Series{State: failure(err)}
	}
	other, err := get(badSelector(s))
	if err != nil {
		return Series{State: failure(err)}
	}
	if len(total) == 0 {
		return Series{State: State{Status: Empty}}
	}
	at := map[int64]float64{}
	for _, p := range other {
		at[p.At.UnixMilli()] = p.Value
	}
	out := Series{State: State{Status: OK}, Step: rule.Step.String()}
	for _, p := range total {
		v, found := at[p.At.UnixMilli()]
		out.Points = append(out.Points, Point{At: stamp(p.At), Ratio: ratio(s, p.Value, v, found)})
	}
	return out
}

func compare(ctx context.Context, q metrics.Querier, rule rules.Card, s rules.SLO, fired time.Time) Compare {
	// window는 at에서 끝나는 창이다. 전체 요청의 시계열이 없으면 nil이다.
	window := func(at time.Time) (*Ratio, error) {
		value := func(sel metrics.Selector) (float64, bool, error) {
			found, err := q.Instant(ctx, metrics.Increase(sel, compareWindow), at)
			if err != nil {
				return 0, false, err
			}
			points, err := one(found)
			if err != nil || len(points) == 0 {
				return 0, false, err
			}
			return points[0].Value, true, nil
		}
		total, has, err := value(s.Total)
		if err != nil {
			return nil, err
		}
		other, found, err := value(badSelector(s))
		if err != nil || !has {
			return nil, err
		}
		r := ratio(s, total, other, found)
		return &r, nil
	}
	now, err := window(fired)
	if err != nil {
		return Compare{State: failure(err)}
	}
	before, err := window(fired.Add(-rule.CompareOffset))
	if err != nil {
		return Compare{State: failure(err)}
	}
	out := Compare{State: State{Status: OK}, Now: now, Before: before}
	if now == nil || before == nil {
		out.Status = Empty
	}
	return out
}

func traces(ctx context.Context, finder TraceFinder, rule rules.Card, t rules.CardTarget, service string, fired, now time.Time) Traces {
	found, err := finder.ServiceTraces(ctx, evidence.ServiceQuery{
		Service: service, MinDuration: time.Duration(t.Trace.MinMS) * time.Millisecond, Error: t.Trace.Status == "error",
		From: fired.Add(-rule.Range), To: now, Limit: rules.MaxCardTraces,
	})
	if err != nil {
		return Traces{State: failure(err)}
	}
	if len(found) == 0 {
		return Traces{State: State{Status: Empty}}
	}
	// 응답 순서에 기대지 않는다.
	slices.SortFunc(found, func(a, b evidence.Match) int {
		return cmp.Or(cmp.Compare(b.Duration, a.Duration), cmp.Compare(a.TraceID, b.TraceID))
	})
	out := Traces{State: State{Status: OK}, Note: noteSearched}
	for _, m := range found[:min(len(found), rule.SampleTraces)] {
		out.Matches = append(out.Matches, Trace{TraceID: m.TraceID, DurationMS: math.Round(float64(m.Duration)/1e3) / 1e3})
	}
	return out
}

// instant는 라벨 조건의 시계열마다 값 하나를 읽는다.
func instant(ctx context.Context, q metrics.Querier, metric string, labels map[string]string, at time.Time) ([]metrics.Series, error) {
	found, err := q.Instant(ctx, metrics.Selector{Metric: metric, Labels: labels}.String(), at)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(found, func(s metrics.Series) bool { return len(s.Points) != 1 }) {
		return nil, errors.New("card: 점이 하나가 아닌 시계열")
	}
	return found, nil
}

// replicaSets는 배포가 가진 ReplicaSet 이름이다. 이름의 앞부분으로 고르지 않고 owner로 고른다.
func replicaSets(ctx context.Context, q metrics.Querier, t rules.CardTarget, at time.Time) (map[string]bool, error) {
	found, err := instant(ctx, q, "kube_replicaset_owner",
		map[string]string{"namespace": t.Namespace, "owner_kind": "Deployment", "owner_name": t.Deployment}, at)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, s := range found {
		out[s.Labels["replicaset"]] = true
	}
	return out, nil
}

func deploys(ctx context.Context, q metrics.Querier, rule rules.Card, t rules.CardTarget, fired, now time.Time) Deploys {
	out := Deploys{State: State{Status: Empty}, Note: noteRollback}
	owned, err := replicaSets(ctx, q, t, now)
	if err != nil {
		out.State = failure(err)
		return out
	}
	created, err := instant(ctx, q, "kube_replicaset_created", map[string]string{"namespace": t.Namespace}, now)
	if err != nil {
		out.State = failure(err)
		return out
	}
	since := fired.Add(-rule.DeployLookback)
	for _, s := range created {
		name, at := s.Labels["replicaset"], time.Unix(int64(s.Points[0].Value), 0)
		if owned[name] && !at.Before(since) && !at.After(now) {
			out.ReplicaSets = append(out.ReplicaSets, ReplicaSet{Name: name, CreatedAt: stamp(at)})
		}
	}
	if len(out.ReplicaSets) == 0 {
		return out
	}
	// stamp는 UTC RFC3339라 문자열 순서가 시각 순서다.
	slices.SortFunc(out.ReplicaSets, func(a, b ReplicaSet) int {
		return cmp.Or(cmp.Compare(b.CreatedAt, a.CreatedAt), cmp.Compare(a.Name, b.Name))
	})
	out.ReplicaSets = out.ReplicaSets[:min(len(out.ReplicaSets), maxDeploys)]
	out.Status = OK
	return out
}

func pods(ctx context.Context, q metrics.Querier, rule rules.Card, t rules.CardTarget, now time.Time) Pods {
	out, err := readPods(ctx, q, rule, t, now)
	if err != nil {
		return Pods{State: failure(err)}
	}
	return out
}

func readPods(ctx context.Context, q metrics.Querier, rule rules.Card, t rules.CardTarget, now time.Time) (Pods, error) {
	empty := Pods{State: State{Status: Empty}}
	owned, err := replicaSets(ctx, q, t, now)
	if err != nil {
		return empty, err
	}
	namespace := map[string]string{"namespace": t.Namespace}
	owners, err := instant(ctx, q, "kube_pod_owner", map[string]string{"namespace": t.Namespace, "owner_kind": "ReplicaSet"}, now)
	if err != nil {
		return empty, err
	}
	mine := map[string]bool{}
	for _, s := range owners {
		if owned[s.Labels["owner_name"]] {
			mine[s.Labels["pod"]] = true
		}
	}

	// kube_pod_status_ready는 condition마다 시계열이 있고 지금 상태의 값이 1이다.
	status, err := instant(ctx, q, "kube_pod_status_ready", namespace, now)
	if err != nil {
		return empty, err
	}
	total, ready := map[string]bool{}, 0
	for _, s := range status {
		pod := s.Labels["pod"]
		if !mine[pod] {
			continue
		}
		total[pod] = true
		if s.Labels["condition"] == "true" && s.Points[0].Value == 1 {
			ready++
		}
	}
	if len(total) == 0 {
		return empty, nil
	}

	expr := "increase(" + metrics.Selector{Metric: "kube_pod_container_status_restarts_total", Labels: namespace}.String() +
		"[" + strconv.FormatInt(int64(rule.Range/time.Second), 10) + "s])"
	increased, err := q.Instant(ctx, expr, now)
	if err != nil {
		return empty, err
	}
	var restarts float64
	for _, s := range increased {
		if len(s.Points) != 1 {
			return empty, errors.New("card: 점이 하나가 아닌 시계열")
		}
		if mine[s.Labels["pod"]] {
			restarts += s.Points[0].Value
		}
	}

	waiting, err := instant(ctx, q, "kube_pod_container_status_waiting_reason", namespace, now)
	if err != nil {
		return empty, err
	}
	reasons := map[string]int64{}
	for _, s := range waiting {
		if mine[s.Labels["pod"]] && s.Points[0].Value == 1 {
			reasons[s.Labels["reason"]]++
		}
	}
	n, rounded := len(total), int64(math.Round(restarts))
	return Pods{State: State{Status: OK}, Ready: &ready, Total: &n, Restarts: &rounded, Waiting: reasons}, nil
}
