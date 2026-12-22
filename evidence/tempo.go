package evidence

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/internal/otlp"
)

const (
	requestTimeout   = 30 * time.Second
	maxResponseBytes = 32 << 20
)

// Tempo는 Tempo HTTP API를 읽는 Source다.
type Tempo struct {
	base    *url.URL
	token   string
	client  http.Client
	timeout time.Duration
}

var _ Source = (*Tempo)(nil)

// NewTempo는 client를 복사해 쓰며 리다이렉트를 따라가지 않는다. client가 nil이면 기본값이다.
// token이 있으면 https나 127.0.0.1 주소만 받는다. 오류에는 주소와 토큰을 넣지 않는다.
func NewTempo(baseURL, token string, client *http.Client) (*Tempo, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("evidence: Tempo 주소는 쿼리 없는 http(s) URL")
	}
	if u.User != nil {
		return nil, errors.New("evidence: Tempo 주소에 자격을 넣지 않음. OPSBOARD_TEMPO_TOKEN을 씀")
	}
	if token != "" && u.Scheme != "https" && u.Hostname() != "127.0.0.1" {
		return nil, errors.New("evidence: 토큰은 https나 127.0.0.1 주소에만 보냄")
	}
	t := &Tempo{base: u, token: token, timeout: requestTimeout}
	if client != nil {
		t.client = *client
	}
	t.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return t, nil
}

// get은 200 응답의 본문을 돌려준다. 실패는 *BackendError다.
func (t *Tempo) get(ctx context.Context, query url.Values, path ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	u := t.base.JoinPath(path...)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, &BackendError{reasonConnect}
	}
	req.Header.Set("Accept", "application/json")
	if t.token != "" {
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	// 전송 오류의 문구에는 주소가 들어 있어 코드만 남긴다.
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, transportError(err, reasonConnect)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &BackendError{"http_" + strconv.Itoa(resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, transportError(err, reasonBadResponse)
	}
	if len(body) > maxResponseBytes {
		return nil, &BackendError{reasonTooLarge}
	}
	return body, nil
}

func transportError(err error, otherwise string) error {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return &BackendError{reasonTimeout}
	}
	return &BackendError{otherwise}
}

// quote는 TraceQL 문자열 리터럴을 만든다.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func traceQL(q EndpointQuery) string {
	duration := strconv.FormatInt(q.MinDuration.Nanoseconds(), 10) + "ns"
	if q.MinDuration%time.Millisecond == 0 {
		duration = strconv.FormatInt(q.MinDuration.Milliseconds(), 10) + "ms"
	}
	method := quote(q.Method)
	return "{ kind = server && resource.service.name = " + quote(q.Service) + " && span.http.route = " + quote(q.Route) +
		" && (span.http.request.method = " + method + " || span.http.method = " + method + ") && duration >= " + duration + " }"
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
	body, err := t.get(ctx, url.Values{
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
		return nil, &BackendError{reasonBadResponse}
	}
	var out []Match
	for _, tr := range res.Traces {
		if len(tr.SpanSets) == 0 || len(tr.SpanSets[0].Spans) == 0 {
			return nil, &BackendError{reasonBadResponse}
		}
		s := tr.SpanSets[0].Spans[0]
		// 검색 응답의 traceID는 앞자리 0이 빠진다.
		id := strings.Repeat("0", max(0, 32-len(tr.TraceID))) + strings.ToLower(tr.TraceID)
		nanos, err := strconv.ParseInt(s.DurationNanos, 10, 64)
		if !isHex(id, 32) || !isHex(s.SpanID, 16) || err != nil || nanos < 0 {
			return nil, &BackendError{reasonBadResponse}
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
		return Trace{}, &BackendError{reasonBadResponse}
	}
	body, err := t.get(ctx, nil, "api", "v2", "traces", traceID)
	if err != nil {
		return Trace{}, err
	}
	var top struct {
		Trace  map[string]json.RawMessage `json:"trace"`
		Status json.RawMessage            `json:"status"`
	}
	if err := json.Unmarshal(body, &top); err != nil || top.Trace == nil {
		return Trace{}, &BackendError{reasonBadResponse}
	}
	// 없는 trace는 HTTP 200과 빈 trace다.
	if len(top.Trace) == 0 {
		return Trace{}, ErrTraceNotFound
	}
	resources, err := otlp.Parse(body)
	if err != nil {
		return Trace{}, &BackendError{reasonBadResponse}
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
		return Span{}, false, &BackendError{reasonBadResponse}
	}
	parent := ""
	if sp.ParentSpanID != "" {
		if parent, ok = hexID(string(sp.ParentSpanID), 8); !ok {
			return Span{}, false, &BackendError{reasonBadResponse}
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
	return Span{ID: id, ParentID: parent, Service: service, Name: Mask(string(sp.Name)), Peer: Mask(peer),
		Kind: kind, Start: start, End: end}, true, nil
}
