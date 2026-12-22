package rules

// SLO 번레이트 판정이다. 계약은 docs/design/v0.2.md의 #8 절에 있다.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/bot-loop/ops-board/metrics"
)

const burnSchema = "ops-board.burn_rule.v1"

var (
	sloID      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelName  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// Burn은 SLO 번레이트 규칙이다. LoadBurn으로만 만든다.
type Burn struct {
	ID          string        `yaml:"id"`
	Version     string        `yaml:"-"`      // 파일 바이트의 SHA-256 앞 16자
	Period      time.Duration `yaml:"period"` // 오류 예산 기간. 어느 창보다 짧을 수 없음
	Windows     []BurnWindow  `yaml:"windows"`
	MinRequests int64         `yaml:"min_requests"` // 긴 창에만 적용
	Stopped     struct {
		Window        time.Duration `yaml:"window"`
		CompareOffset time.Duration `yaml:"compare_offset"`
	} `yaml:"stopped"`
	SLOs []SLO `yaml:"slos"`
}

// BurnWindow는 두 창의 번레이트가 모두 Factor를 넘으면 걸리는 창 쌍이다.
type BurnWindow struct {
	Long     time.Duration `yaml:"long"`
	Short    time.Duration `yaml:"short"`
	Factor   float64       `yaml:"factor"`
	Severity string        `yaml:"severity"` // page, ticket
}

// SLO는 목표 하나다. Good과 Errors 가운데 하나만 있다.
type SLO struct {
	ID        string            `yaml:"id"`
	Service   string            `yaml:"service"`
	Objective float64           `yaml:"objective"`
	Total     metrics.Selector  `yaml:"total"`
	Good      *metrics.Selector `yaml:"good"`
	Errors    *metrics.Selector `yaml:"errors"`
}

type burnFile struct {
	Schema string `yaml:"schema"`
	Burn   `yaml:",inline"`
}

// LoadBurn은 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadBurn(r io.Reader) (Burn, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Burn{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f burnFile
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Burn{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != burnSchema {
		return Burn{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	if err := f.validate(); err != nil {
		return Burn{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	f.Version = hex.EncodeToString(sum[:8])
	return f.Burn, nil
}

// wholeSeconds는 식에 초 단위로 넣을 수 있는 양의 길이인지다.
func wholeSeconds(d time.Duration) bool { return d > 0 && d%time.Second == 0 }

// validate의 오류 문구는 필드 이름으로 시작한다.
func (b Burn) validate() error {
	if !ruleID.MatchString(b.ID) {
		return fmt.Errorf("id %q", b.ID)
	}
	if len(b.Windows) == 0 {
		return errors.New("windows가 비어 있음")
	}
	for i, w := range b.Windows {
		if !wholeSeconds(w.Long) || !wholeSeconds(w.Short) || w.Short >= w.Long || w.Long > b.Period {
			return fmt.Errorf("windows는 0 < short < long <= period인 초 단위: %s/%s", w.Long, w.Short)
		}
		// NaN도 거부하도록 큰지를 묻는다.
		if !(w.Factor > 0) || math.IsInf(w.Factor, 1) {
			return fmt.Errorf("windows.factor %v", w.Factor)
		}
		if w.Severity != "page" && w.Severity != "ticket" {
			return fmt.Errorf("windows.severity %q", w.Severity)
		}
		if slices.ContainsFunc(b.Windows[:i], func(o BurnWindow) bool { return o.Long == w.Long && o.Short == w.Short }) {
			return fmt.Errorf("windows의 %s/%s 반복", w.Long, w.Short)
		}
	}
	if b.MinRequests < 1 {
		return fmt.Errorf("min_requests %d", b.MinRequests)
	}
	if !wholeSeconds(b.Stopped.Window) || !wholeSeconds(b.Stopped.CompareOffset) {
		return fmt.Errorf("stopped는 양의 초 단위: %s, %s", b.Stopped.Window, b.Stopped.CompareOffset)
	}
	if len(b.SLOs) == 0 {
		return errors.New("slos가 비어 있음")
	}
	for i, s := range b.SLOs {
		if !sloID.MatchString(s.ID) || slices.ContainsFunc(b.SLOs[:i], func(o SLO) bool { return o.ID == s.ID }) {
			return fmt.Errorf("slos.id %q: 형식이 다르거나 중복", s.ID)
		}
		if err := b.validateSLO(s); err != nil {
			return fmt.Errorf("slos.%s: %w", s.ID, err)
		}
	}
	return nil
}

func (b Burn) validateSLO(s SLO) error {
	if s.Service == "" {
		return errors.New("service가 비어 있음")
	}
	if !(s.Objective > 0 && s.Objective < 1) {
		return fmt.Errorf("objective는 (0, 1): %v", s.Objective)
	}
	for _, w := range b.Windows {
		// 모든 요청이 실패해도 배수를 넘지 못하면 울릴 수 없다. 1과 같은 조합이 부동소수점 오차로 통과하지 않게 여유를 둔다.
		if w.Factor*(1-s.Objective) >= 1-1e-9 {
			return fmt.Errorf("factor %v는 objective %v에서 넘을 수 없음", w.Factor, s.Objective)
		}
	}
	if (s.Good == nil) == (s.Errors == nil) {
		return errors.New("good과 errors 가운데 하나만 적음")
	}
	if len(s.Total.Labels) == 0 {
		return errors.New("total에 라벨이 없음")
	}
	other := s.Good
	if other == nil {
		other = s.Errors
	}
	for _, sel := range []metrics.Selector{s.Total, *other} {
		if !metricName.MatchString(sel.Metric) {
			return fmt.Errorf("metric %q", sel.Metric)
		}
		for name, value := range sel.Labels {
			if !labelName.MatchString(name) || value == "" {
				return fmt.Errorf("labels %q: 이름 형식이 다르거나 값이 빔", name)
			}
		}
	}
	return nil
}

// Verdict는 SLO 하나의 판정이다.
type BurnVerdict string

const (
	BurnPage       BurnVerdict = "page"
	BurnStopped    BurnVerdict = "stopped"
	BurnTicket     BurnVerdict = "ticket"
	BurnLowTraffic BurnVerdict = "low_traffic"
	BurnNoData     BurnVerdict = "no_data"
	BurnOK         BurnVerdict = "ok"
)

// 창 쌍의 상태다.
const (
	WindowExceeded   = "exceeded"
	WindowWithin     = "within"
	WindowLowTraffic = "low_traffic"
	WindowNoData     = "no_data" // good의 시계열이 없어 번레이트를 모름
)

// BurnResult는 SLO 하나의 판정 결과다.
type BurnResult struct {
	ID        string             `json:"id"`
	Service   string             `json:"service"`
	Objective float64            `json:"objective"`
	Verdict   BurnVerdict        `json:"verdict"`
	Windows   []BurnWindowResult `json:"windows"`
	// Code는 알림의 원인 코드다. burn_<긴 창>_<짧은 창>이나 stopped. 알림이 없으면 빈 문자열
	Code string `json:"-"`
}

// BurnWindowResult의 요청 수는 increase의 추정값을 반올림한 것이다. 판정은 반올림 전 값으로 한다.
// 나쁜 요청 수를 모르는 창의 LongBad, LongBurn, ShortBurn은 null이다.
type BurnWindowResult struct {
	Long         string   `json:"long"`
	Short        string   `json:"short"`
	Factor       float64  `json:"factor"`
	Severity     string   `json:"severity"`
	LongRequests int64    `json:"long_requests"`
	LongBad      *int64   `json:"long_bad"`
	LongBurn     *float64 `json:"long_burn"`
	ShortBurn    *float64 `json:"short_burn"`
	State        string   `json:"state"`
}

// windowCount는 창 하나의 요청 수다.
type windowCount struct {
	total, bad float64
	series     bool // 전체 요청의 시계열이 있음
	known      bool // bad를 앎
}

// EvaluateBurn은 SLO마다 now 시점의 판정을 낸다. 조회가 하나라도 실패하면 결과가 없다.
func EvaluateBurn(ctx context.Context, q metrics.Querier, rule Burn, now time.Time) ([]BurnResult, error) {
	out := make([]BurnResult, 0, len(rule.SLOs))
	for _, slo := range rule.SLOs {
		r, err := evaluateSLO(ctx, q, rule, slo, now)
		if err != nil {
			return nil, fmt.Errorf("rules: %s 조회: %w", slo.ID, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// sum은 sum(...) 식의 값이다. 시계열이 없으면 ok가 false다.
func sum(ctx context.Context, q metrics.Querier, expr string, at time.Time) (v float64, ok bool, err error) {
	series, err := q.Instant(ctx, expr, at)
	if err != nil || len(series) == 0 {
		return 0, false, err
	}
	if len(series) != 1 || len(series[0].Points) != 1 {
		return 0, false, fmt.Errorf("sum의 결과가 시계열 %d개", len(series))
	}
	return series[0].Points[0].Value, true, nil
}

func count(ctx context.Context, q metrics.Querier, slo SLO, window time.Duration, at time.Time) (windowCount, error) {
	total, series, err := sum(ctx, q, metrics.Increase(slo.Total, window), at)
	if err != nil {
		return windowCount{}, err
	}
	other := slo.Errors
	if slo.Good != nil {
		other = slo.Good
	}
	v, ok, err := sum(ctx, q, metrics.Increase(*other, window), at)
	if err != nil {
		return windowCount{}, err
	}
	c := windowCount{total: total, series: series, known: true}
	switch {
	case total == 0:
	case slo.Good == nil:
		// 오류가 난 적이 없으면 시계열이 없어 0이다.
		c.bad = v
	case ok:
		c.bad = max(0, total-v)
	default:
		// good의 시계열이 없으면 0건으로 보지 않는다. 라벨을 잘못 적은 설정이 전면 장애가 된다.
		c.known = false
	}
	return c, nil
}

func (c windowCount) burn(objective float64) float64 {
	if c.total == 0 {
		return 0
	}
	return c.bad / c.total / (1 - objective)
}

func evaluateSLO(ctx context.Context, q metrics.Querier, rule Burn, slo SLO, now time.Time) (BurnResult, error) {
	lengths := []time.Duration{rule.Stopped.Window}
	for _, w := range rule.Windows {
		lengths = append(lengths, w.Long, w.Short)
	}
	slices.Sort(lengths)
	counts := map[time.Duration]windowCount{}
	anySeries, unknown := false, false
	for _, d := range slices.Compact(lengths) {
		c, err := count(ctx, q, slo, d, now)
		if err != nil {
			return BurnResult{}, err
		}
		counts[d] = c
		anySeries = anySeries || c.series
		unknown = unknown || !c.known
	}
	before, series, err := sum(ctx, q,
		metrics.IncreaseOffset(slo.Total, rule.Stopped.Window, rule.Stopped.CompareOffset), now)
	if err != nil {
		return BurnResult{}, err
	}
	anySeries = anySeries || series

	out := BurnResult{ID: slo.ID, Service: slo.Service, Objective: slo.Objective}
	var page, ticket string // 처음 걸린 쌍의 코드
	low := false
	for _, w := range rule.Windows {
		long, short := counts[w.Long], counts[w.Short]
		r := BurnWindowResult{Long: w.Long.String(), Short: w.Short.String(), Factor: w.Factor, Severity: w.Severity,
			LongRequests: int64(math.Round(long.total)), State: WindowWithin}
		if long.known {
			bad, burn := int64(math.Round(long.bad)), long.burn(slo.Objective)
			r.LongBad, r.LongBurn = &bad, &burn
		}
		if short.known {
			burn := short.burn(slo.Objective)
			r.ShortBurn = &burn
		}
		switch {
		case long.total < float64(rule.MinRequests):
			r.State, low = WindowLowTraffic, true
		case !long.known || !short.known:
			r.State = WindowNoData
		case *r.LongBurn > w.Factor && *r.ShortBurn > w.Factor:
			r.State = WindowExceeded
			code := "burn_" + shortDuration(w.Long) + "_" + shortDuration(w.Short)
			if w.Severity == "page" && page == "" {
				page = code
			}
			if w.Severity == "ticket" && ticket == "" {
				ticket = code
			}
		}
		out.Windows = append(out.Windows, r)
	}

	// 멈춘 서비스는 지표가 사라지므로 0과 시계열 없음을 같이 본다.
	stopped := counts[rule.Stopped.Window].total == 0 && before >= float64(rule.MinRequests)
	switch {
	case page != "":
		out.Verdict, out.Code = BurnPage, page
	case stopped:
		out.Verdict, out.Code = BurnStopped, "stopped"
	case ticket != "":
		out.Verdict, out.Code = BurnTicket, ticket
	case !anySeries:
		// 시계열이 하나도 없으면 모든 쌍의 요청이 0이라 low_traffic보다 먼저 본다.
		out.Verdict = BurnNoData
	case low:
		out.Verdict = BurnLowTraffic
	case unknown:
		out.Verdict = BurnNoData
	default:
		out.Verdict = BurnOK
	}
	return out, nil
}

// shortDuration은 72h, 5m처럼 가장 큰 단위 하나로 쓴다.
func shortDuration(d time.Duration) string {
	switch {
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%ds", d/time.Second)
}
