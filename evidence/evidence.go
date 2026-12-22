// Package evidence는 후보 엔드포인트의 표본 trace에서 임계 경로와 순차 호출을 뽑고 캐시 미스 비용을 계산한다.
// 계약은 docs/design/v0.1.md의 #5, #6 절에 있다.
package evidence

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

const (
	searchLimit = 20 // 하루 검색이 돌려받는 trace 수
	maxDays     = 3  // 표본을 찾아보는 느린 날 수
)

var (
	ErrBackend       = errors.New("evidence: trace 저장소 조회 실패")
	ErrTraceNotFound = errors.New("evidence: 없는 trace")
	ErrBadTrace      = errors.New("evidence: 루트 span이 없거나 길이가 0")
)

// 조회 실패의 코드다. 200 밖 응답은 http_<상태 코드>다.
const (
	reasonTimeout     = "timeout"
	reasonConnect     = "connect"
	reasonBadResponse = "bad_response"
	reasonTooLarge    = "too_large"
)

// BackendError는 ErrBackend의 원인 코드다. 주소, 토큰, 응답 본문을 담지 않는다.
type BackendError struct{ Reason string }

func (e *BackendError) Error() string { return ErrBackend.Error() + ": " + e.Reason }

// Is는 errors.Is(err, ErrBackend)를 만족시킨다.
func (e *BackendError) Is(target error) bool { return target == ErrBackend }

// Kind는 span 종류다.
type Kind int

const (
	KindOther Kind = iota
	KindServer
	KindClient
)

// Span은 trace의 span 하나다.
type Span struct {
	ID, ParentID        string // 16진 소문자. 루트의 ParentID는 빈 문자열
	Service, Name, Peer string // Name과 Peer는 Mask를 거친 값
	Kind                Kind   // server, client, 그 밖
	Start, End          int64  // 유닉스 나노초
}

// Trace는 조회한 trace 하나다.
type Trace struct {
	ID      string
	Spans   []Span
	Partial bool
}

// Match는 검색에 걸린 서버 span이다.
type Match struct {
	TraceID, SpanID string
	Duration        time.Duration
}

// EndpointQuery는 한 엔드포인트의 느린 요청 검색이다.
type EndpointQuery struct {
	sketch.Key
	MinDuration time.Duration
	From, To    time.Time
	Limit       int
}

// CacheMissQuery는 한 (서비스, 접두사)의 캐시 미스 검색이다.
type CacheMissQuery struct {
	Service, KeyPrefix string
	From, To           time.Time
	Limit              int
}

// Source는 trace를 읽는 곳이다. *Tempo가 만족한다.
type Source interface {
	EndpointTraces(ctx context.Context, q EndpointQuery) ([]Match, error)
	Trace(ctx context.Context, traceID string) (Trace, error)
	// CacheMissTraces는 trace마다 걸린 미스 span 하나를 돌려준다.
	CacheMissTraces(ctx context.Context, q CacheMissQuery) ([]Match, error)
}

// SlowDay는 후보가 느렸던 날 하루의 업무 시간대다.
type SlowDay struct {
	Date     string
	From, To time.Time
	P50      time.Duration
}

// Request는 후보 하나의 근거를 만드는 입력이다.
type Request struct {
	sketch.Key
	MinDuration        time.Duration
	Days               []SlowDay // 순서는 상관없다
	SampleTraces       int
	TopSpans           int
	SequentialMinCalls int
}

// Status는 근거를 붙인 결과다.
type Status string

const (
	StatusOK           Status = "ok"
	StatusNoSample     Status = "no_sample"
	StatusUnavailable  Status = "unavailable"
	StatusSkipped      Status = "skipped"       // max_candidates 밖
	StatusNotRequested Status = "not_requested" // trace 저장소를 주지 않음
)

// Evidence는 후보 하나의 근거다.
type Evidence struct {
	Status  Status   `json:"status"`
	Reason  string   `json:"reason,omitempty"` // unavailable에만
	Samples []Sample `json:"samples,omitempty"`
}

// Sample은 표본 trace 하나에서 뽑은 것이다.
type Sample struct {
	TraceID      string       `json:"trace_id"`
	Date         string       `json:"date"`
	DurationMS   float64      `json:"duration_ms"`
	Partial      bool         `json:"partial"`
	DroppedSpans int          `json:"dropped_spans"`
	TopSpans     []TopSpan    `json:"top_spans"`
	Sequential   []Repetition `json:"sequential"`
}

// TopSpan은 임계 경로에서 같은 대상의 직접 시간을 합친 것이다.
type TopSpan struct {
	Service string  `json:"service"`
	Name    string  `json:"name"`
	Peer    string  `json:"peer"`
	Spans   int     `json:"spans"`
	SelfMS  float64 `json:"self_ms"`
}

// Repetition은 SequentialCalls의 출력 모양이다.
type Repetition struct {
	Service        string  `json:"service"`
	Name           string  `json:"name"`
	Peer           string  `json:"peer"`
	Calls          int     `json:"calls"`
	TotalMS        float64 `json:"total_ms"`
	OnCriticalPath bool    `json:"on_critical_path"`
}

// Collect는 후보 하나의 근거를 만든다. 조회 실패는 Evidence.Status에 남기고 오류로 돌려주지 않는다.
// 가장 최근 느린 날부터 찾고, 쓸 표본이 하나도 없으면 앞선 날로 옮긴다.
func Collect(ctx context.Context, src Source, r Request) Evidence {
	days := slices.Clone(r.Days)
	slices.SortFunc(days, func(a, b SlowDay) int { return b.From.Compare(a.From) })
	for _, day := range days[:min(len(days), maxDays)] {
		samples, err := collectDay(ctx, src, r, day)
		if err != nil {
			return unavailable(err)
		}
		if len(samples) > 0 {
			return Evidence{Status: StatusOK, Samples: samples}
		}
	}
	return Evidence{Status: StatusNoSample}
}

func unavailable(err error) Evidence {
	reason := reasonBadResponse
	var backend *BackendError
	if errors.As(err, &backend) {
		reason = backend.Reason
	}
	return Evidence{Status: StatusUnavailable, Reason: reason}
}

func collectDay(ctx context.Context, src Source, r Request, day SlowDay) ([]Sample, error) {
	matches, err := src.EndpointTraces(ctx, EndpointQuery{
		Key: r.Key, MinDuration: r.MinDuration, From: day.From, To: day.To, Limit: searchLimit,
	})
	if err != nil {
		return nil, err
	}
	// 가장 느린 요청이 아니라 그날 p50에 가까운 보통 요청을 고른다.
	distance := func(m Match) time.Duration { return (m.Duration - day.P50).Abs() }
	slices.SortFunc(matches, func(a, b Match) int {
		return cmp.Or(cmp.Compare(distance(a), distance(b)), cmp.Compare(a.TraceID, b.TraceID))
	})
	var out []Sample
	for _, m := range matches {
		if len(out) == r.SampleTraces {
			break
		}
		trace, err := src.Trace(ctx, m.TraceID)
		if errors.Is(err, ErrTraceNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		path, err := Critical(trace.Spans, m.SpanID)
		if errors.Is(err, ErrBadTrace) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, sample(r, day.Date, trace, m.SpanID, path))
	}
	return out, nil
}

func sample(r Request, date string, trace Trace, rootID string, path CriticalPath) Sample {
	byID := newTree(trace.Spans, rootID).byID
	root := byID[rootID]
	s := Sample{
		TraceID: trace.ID, Date: date, DurationMS: millis(time.Duration(root.End - root.Start)),
		Partial: trace.Partial, DroppedSpans: path.Dropped, TopSpans: []TopSpan{}, Sequential: []Repetition{},
	}

	self := map[target]time.Duration{}
	count := map[target]int{}
	for _, item := range path.Items {
		k := targetOf(byID[item.SpanID])
		self[k] += item.Self
		count[k]++
	}
	keys := make([]target, 0, len(self))
	for k := range self {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b target) int { return cmp.Or(cmp.Compare(self[b], self[a]), compareTarget(a, b)) })
	for _, k := range keys[:min(len(keys), r.TopSpans)] {
		s.TopSpans = append(s.TopSpans, TopSpan{Service: k.service, Name: k.name, Peer: k.peer, Spans: count[k], SelfMS: millis(self[k])})
	}

	for _, c := range Sequential(trace.Spans, rootID, path, r.SequentialMinCalls) {
		s.Sequential = append(s.Sequential, Repetition{
			Service: c.Service, Name: c.Name, Peer: c.Peer, Calls: c.Calls,
			TotalMS: millis(c.Total), OnCriticalPath: c.OnCriticalPath,
		})
	}
	return s
}

// millis는 ms를 소수 셋째 자리로 낸다.
func millis(d time.Duration) float64 { return math.Round(float64(d)/1e3) / 1e3 }
