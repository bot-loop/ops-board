package evidence

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/internal/backend"
	"github.com/bot-loop/ops-board/internal/otlp"
)

// Tempo는 Tempo HTTP API를 읽는 Source다.
type Tempo struct{ backend *backend.Client }

var _ Source = (*Tempo)(nil)

// NewTempo의 주소와 토큰 규칙은 backend.New와 같다.
func NewTempo(baseURL, token string, client *http.Client) (*Tempo, error) {
	c, err := backend.New(baseURL, token, client)
	if err != nil {
		return nil, fmt.Errorf("evidence: Tempo(토큰은 OPSBOARD_TEMPO_TOKEN): %w", err)
	}
	return &Tempo{backend: c}, nil
}

// quote는 TraceQL 문자열 리터럴을 만든다.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func traceQL(q EndpointQuery) string {
	method := quote(q.Method)
	return "{ kind = server && resource.service.name = " + quote(q.Service) + " && span.http.route = " + quote(q.Route) +
		" && (span.http.request.method = " + method + " || span.http.method = " + method + ") && duration >= " + durationQL(q.MinDuration) + " }"
}

// ServiceQuery는 서비스 하나의 느린 요청이나 오류 요청 검색이다.
type ServiceQuery struct {
	Service     string
	MinDuration time.Duration // 0이면 Error가 true여야 함
	Error       bool
	From, To    time.Time
	Limit       int
}

// ServiceTraces는 trace마다 걸린 서버 span 하나를 돌려준다.
func (t *Tempo) ServiceTraces(ctx context.Context, q ServiceQuery) ([]Match, error) {
	if q.MinDuration <= 0 && !q.Error {
		return nil, errors.New("evidence: MinDuration이나 Error가 필요함")
	}
	ql := "{ kind = server && resource.service.name = " + quote(q.Service)
	if q.MinDuration > 0 {
		ql += " && duration >= " + durationQL(q.MinDuration)
	}
	if q.Error {
		ql += " && status = error"
	}
	return t.search(ctx, ql+" }", q.From, q.To, q.Limit)
}

// durationQL은 TraceQL 길이 리터럴을 만든다. ms로 떨어지지 않으면 ns로 쓴다.
func durationQL(d time.Duration) string {
	if d%time.Millisecond == 0 {
		return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
	}
	return strconv.FormatInt(d.Nanoseconds(), 10) + "ns"
}

// EndpointTraces는 Source를 만족한다. trace마다 걸린 서버 span 하나를 돌려준다.
func (t *Tempo) EndpointTraces(ctx context.Context, q EndpointQuery) ([]Match, error) {
	return t.search(ctx, traceQL(q), q.From, q.To, q.Limit)
}

// CacheMissTraces는 Source를 만족한다. trace마다 걸린 미스 span 하나를 돌려준다.
func (t *Tempo) CacheMissTraces(ctx context.Context, q CacheMissQuery) ([]Match, error) {
	ql := "{ resource.service.name = " + quote(q.Service) + " && span.opsboard.cache.key_prefix = " + quote(q.KeyPrefix) +
		" && span.opsboard.cache.hit = false }"
	return t.search(ctx, ql, q.From, q.To, q.Limit)
}

func (t *Tempo) search(ctx context.Context, ql string, from, to time.Time, limit int) ([]Match, error) {
	body, err := t.backend.Get(ctx, url.Values{
		"q":     {ql},
		"start": {strconv.FormatInt(from.Unix(), 10)},
		"end":   {strconv.FormatInt(to.Unix(), 10)},
		"limit": {strconv.Itoa(limit)},
		"spss":  {"1"},
	}, "api", "search")
	if err != nil {
		return nil, err
	}
	var res struct {
		Traces []struct {
			TraceID  string `json:"traceID"`
			SpanSets []struct {
				Spans []struct {
					SpanID        string `json:"spanID"`
					DurationNanos string `json:"durationNanos"`
				} `json:"spans"`
			} `json:"spanSets"`
		} `json:"traces"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, &BackendError{Reason: reasonBadResponse}
	}
	var out []Match
	for _, tr := range res.Traces {
		if len(tr.SpanSets) == 0 || len(tr.SpanSets[0].Spans) == 0 {
			return nil, &BackendError{Reason: reasonBadResponse}
		}
		s := tr.SpanSets[0].Spans[0]
		// 검색 응답의 traceID는 앞자리 0이 빠진다.
		id := strings.Repeat("0", max(0, 32-len(tr.TraceID))) + strings.ToLower(tr.TraceID)
		nanos, err := strconv.ParseInt(s.DurationNanos, 10, 64)
		if !isHex(id, 32) || !isHex(s.SpanID, 16) || err != nil || nanos < 0 {
			return nil, &BackendError{Reason: reasonBadResponse}
		}
		out = append(out, Match{TraceID: id, SpanID: strings.ToLower(s.SpanID), Duration: time.Duration(nanos)})
	}
	return out, nil
}

func isHex(s string, length int) bool {
	_, err := hex.DecodeString(s)
	return len(s) == length && err == nil
}

// hexID는 16진수나 base64로 온 size바이트 ID를 16진 소문자로 맞춘다.
func hexID(s string, size int) (string, bool) {
	if isHex(s, 2*size) {
		return strings.ToLower(s), true
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != size {
		return "", false
	}
	return hex.EncodeToString(b), true
}

// Trace는 Source를 만족한다.
func (t *Tempo) Trace(ctx context.Context, traceID string) (Trace, error) {
	if !isHex(traceID, 32) {
		return Trace{}, &BackendError{Reason: reasonBadResponse}
	}
	body, err := t.backend.Get(ctx, nil, "api", "v2", "traces", traceID)
	if err != nil {
		return Trace{}, err
	}
	var top struct {
		Trace  map[string]json.RawMessage `json:"trace"`
		Status json.RawMessage            `json:"status"`
	}
	if err := json.Unmarshal(body, &top); err != nil || top.Trace == nil {
		return Trace{}, &BackendError{Reason: reasonBadResponse}
	}
	// 없는 trace는 HTTP 200과 빈 trace다.
	if len(top.Trace) == 0 {
		return Trace{}, ErrTraceNotFound
	}
	resources, err := otlp.Parse(body)
	if err != nil {
		return Trace{}, &BackendError{Reason: reasonBadResponse}
	}
	status := string(top.Status)
	out := Trace{ID: traceID, Partial: status == `"PARTIAL"` || status == "1"}
	for _, rs := range resources {
		service, _ := otlp.String(rs.Resource.Attributes, "service.name")
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				span, ok, err := convert(service, sp)
				if err != nil {
					return Trace{}, fmt.Errorf("span 해석: %w", err)
				}
				if ok {
					out.Spans = append(out.Spans, span)
				}
			}
		}
	}
	return out, nil
}

// convert는 시각이 없는 span이면 false를 돌려준다. ID 형식이 다르면 응답 전체를 믿지 않는다.
func convert(service string, sp otlp.Span) (Span, bool, error) {
	id, ok := hexID(sp.SpanID, 8)
	if !ok {
		return Span{}, false, &BackendError{Reason: reasonBadResponse}
	}
	parent := ""
	if sp.ParentSpanID != "" {
		if parent, ok = hexID(string(sp.ParentSpanID), 8); !ok {
			return Span{}, false, &BackendError{Reason: reasonBadResponse}
		}
	}
	start, end, ok := sp.Times()
	if !ok {
		return Span{}, false, nil
	}
	kind := KindOther
	switch {
	case sp.IsKind(2, "SPAN_KIND_SERVER"):
		kind = KindServer
	case sp.IsKind(3, "SPAN_KIND_CLIENT"):
		kind = KindClient
	}
	peer := ""
	for _, key := range []string{"server.address", "peer.service", "db.system.name", "db.system"} {
		if v, ok := otlp.String(sp.Attributes, key); ok && v != "" {
			peer = v
			break
		}
	}
	return Span{ID: id, ParentID: parent, Service: Mask(service), Name: Mask(string(sp.Name)), Peer: Mask(peer),
		Kind: kind, Start: start, End: end}, true, nil
}
