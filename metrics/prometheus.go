// Package metrics는 Prometheus HTTP API를 조회한다. 식은 코드가 만든다.
// 계약은 docs/design/v0.2.md의 #8 「조회」 절에 있다.
package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/internal/backend"
)

// Point는 시계열의 값 하나다.
type Point struct {
	At    time.Time
	Value float64
}

// Series는 라벨 묶음 하나의 값이다.
type Series struct {
	Labels map[string]string
	Points []Point
}

// Querier는 *Prometheus가 만족한다.
type Querier interface {
	Instant(ctx context.Context, expr string, at time.Time) ([]Series, error)
	Range(ctx context.Context, expr string, from, to time.Time, step time.Duration) ([]Series, error)
}

// Prometheus는 Prometheus HTTP API를 읽는다.
type Prometheus struct{ client *backend.Client }

var _ Querier = (*Prometheus)(nil)

// NewPrometheus의 주소와 토큰 규칙은 backend.New와 같다.
func NewPrometheus(baseURL, token string, client *http.Client) (*Prometheus, error) {
	c, err := backend.New(baseURL, token, client)
	if err != nil {
		return nil, fmt.Errorf("metrics: Prometheus(토큰은 OPSBOARD_PROMETHEUS_TOKEN): %w", err)
	}
	return &Prometheus{client: c}, nil
}

// Instant는 at 시점의 즉시 조회다. 시계열마다 점이 하나다.
func (p *Prometheus) Instant(ctx context.Context, expr string, at time.Time) ([]Series, error) {
	return p.query(ctx, "query", "vector", url.Values{"query": {expr}, "time": {unix(at)}})
}

// Range는 from부터 to까지 step마다의 값을 읽는 범위 조회다.
func (p *Prometheus) Range(ctx context.Context, expr string, from, to time.Time, step time.Duration) ([]Series, error) {
	return p.query(ctx, "query_range", "matrix", url.Values{"query": {expr}, "start": {unix(from)}, "end": {unix(to)},
		"step": {strconv.FormatInt(int64(step/time.Second), 10)}})
}

func unix(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

// query는 /api/v1/<endpoint>의 응답을 읽는다. resultType은 vector나 matrix다.
// warnings가 있는 응답은 일부만 읽은 결과일 수 있어 실패로 본다.
func (p *Prometheus) query(ctx context.Context, endpoint, resultType string, params url.Values) ([]Series, error) {
	body, err := p.client.Get(ctx, params, "api", "v1", endpoint)
	if err != nil {
		return nil, err
	}
	bad := &backend.Error{Reason: backend.ReasonBadResponse}
	var res struct {
		Status   string   `json:"status"`
		Warnings []string `json:"warnings"`
		Data     struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string   `json:"metric"`
				Value  []json.RawMessage   `json:"value"`  // vector
				Values [][]json.RawMessage `json:"values"` // matrix
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, bad
	}
	if res.Status != "success" || len(res.Warnings) > 0 || res.Data.ResultType != resultType || res.Data.Result == nil {
		return nil, bad
	}
	out := make([]Series, 0, len(res.Data.Result))
	for _, r := range res.Data.Result {
		raw := r.Values
		if resultType == "vector" {
			raw = [][]json.RawMessage{r.Value}
		}
		points := make([]Point, len(raw))
		for i, v := range raw {
			point, ok := parsePoint(v)
			if !ok {
				return nil, bad
			}
			points[i] = point
		}
		out = append(out, Series{Labels: r.Metric, Points: points})
	}
	return out, nil
}

// parsePoint는 [유닉스 초, "값"]을 읽는다. 0으로 나눈 값은 "+Inf"처럼 오므로 유한한 수만 받는다.
func parsePoint(raw []json.RawMessage) (Point, bool) {
	if len(raw) != 2 {
		return Point{}, false
	}
	var seconds float64
	var text string
	if json.Unmarshal(raw[0], &seconds) != nil || json.Unmarshal(raw[1], &text) != nil {
		return Point{}, false
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return Point{}, false
	}
	return Point{At: time.UnixMilli(int64(math.Round(seconds * 1000))).UTC(), Value: v}, true
}

// Selector는 지표 이름과 등호 라벨이다. 이름의 형식은 만드는 쪽이 검사한다.
type Selector struct {
	Metric string            `yaml:"metric"`
	Labels map[string]string `yaml:"labels"`
}

var escapeValue = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// String은 라벨을 이름순으로 낸다.
func (s Selector) String() string {
	if len(s.Labels) == 0 {
		return s.Metric
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		parts = append(parts, k+`="`+escapeValue.Replace(s.Labels[k])+`"`)
	}
	return s.Metric + "{" + strings.Join(parts, ",") + "}"
}

// Increase는 window 동안 늘어난 수의 합을 구하는 식이다. window는 초 단위다.
func Increase(s Selector, window time.Duration) string {
	return fmt.Sprintf("sum(increase(%s[%ds]))", s, int64(window/time.Second))
}

// IncreaseOffset은 조회 시점보다 offset 앞에서 끝나는 window의 Increase다.
func IncreaseOffset(s Selector, window, offset time.Duration) string {
	return fmt.Sprintf("sum(increase(%s[%ds] offset %ds))", s, int64(window/time.Second), int64(offset/time.Second))
}
