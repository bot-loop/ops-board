package evidence

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

const (
	testTraceID = "0ab1ebcdd367647c027d64b0e294c47f"
	testRootID  = "00f067aa0ba902b7"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tempo는 handler를 띄운 가짜 Tempo의 클라이언트다.
func tempo(t *testing.T, token string, handler http.HandlerFunc) *Tempo {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := NewTempo(srv.URL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func respond(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

func query(service, route string) EndpointQuery {
	return EndpointQuery{Key: sketch.Key{Service: service, Method: "GET", Route: route}, MinDuration: 300 * time.Millisecond,
		From: time.Unix(1000, 0), To: time.Unix(4600, 0), Limit: 20}
}

func reason(t *testing.T, err error) string {
	t.Helper()
	var backend *BackendError
	if !errors.Is(err, ErrBackend) || !errors.As(err, &backend) {
		t.Fatalf("err = %v", err)
	}
	return backend.Reason
}

func TestTempoPadsTraceID(t *testing.T) {
	var path, params string
	c := tempo(t, "", func(w http.ResponseWriter, r *http.Request) {
		path, params = r.URL.Path, r.URL.RawQuery
		respond(fixture(t, "tempo-search.json"))(w, r)
	})
	got, err := c.EndpointTraces(t.Context(), query("orders", "/orders/{id}"))
	if err != nil {
		t.Fatal(err)
	}
	want := Match{TraceID: testTraceID, SpanID: testRootID, Duration: 375381 * time.Microsecond}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got = %+v", got)
	}
	if path != "/api/search" || !strings.Contains(params, "end=4600&limit=20") || !strings.Contains(params, "&spss=1&start=1000") {
		t.Errorf("%s?%s", path, params)
	}
}

func TestTempoDecodesBase64IDs(t *testing.T) {
	var path string
	c := tempo(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		respond(fixture(t, "tempo-trace.json"))(w, r)
	})
	got, err := c.Trace(t.Context(), testTraceID)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/v2/traces/"+testTraceID || got.ID != testTraceID || got.Partial || len(got.Spans) != 7 {
		t.Fatalf("%s %+v", path, got)
	}
	root, child := got.Spans[0], got.Spans[1]
	if root.ID != testRootID || root.ParentID != "" || root.Kind != KindServer || root.Service != "orders" {
		t.Errorf("root = %+v", root)
	}
	if child.ID != "1000000000000001" || child.ParentID != testRootID || child.Kind != KindClient ||
		child.Peer != "inventory" || child.Name != "GET /stock/{id}" || child.End-child.Start != 62_000_000 {
		t.Errorf("child = %+v", child)
	}
}

func TestTempoReadsHexIDsNumericKindAndPartial(t *testing.T) {
	c := tempo(t, "", respond(`{"status":"PARTIAL","trace":{"resourceSpans":[{"scopeSpans":[{"spans":[`+
		`{"spanId":"00F067AA0BA902B7","kind":3,"startTimeUnixNano":"1","endTimeUnixNano":"2",`+
		`"attributes":[{"key":"db.system","value":{"stringValue":"redis"}},{"key":"peer.service","value":{"stringValue":"cache"}}]},`+
		`{"spanId":"1000000000000001","startTimeUnixNano":"2","endTimeUnixNano":"1"}]}]}]}}`))
	got, err := c.Trace(t.Context(), testTraceID)
	if err != nil {
		t.Fatal(err)
	}
	// 끝이 시작보다 앞선 span은 뺀다. peer.service가 db.system보다 먼저다.
	want := Span{ID: testRootID, Kind: KindClient, Peer: "cache", Start: 1, End: 2}
	if !got.Partial || len(got.Spans) != 1 || got.Spans[0] != want {
		t.Fatalf("got = %+v", got)
	}
}

func TestTempoMissingTraceIs200(t *testing.T) {
	c := tempo(t, "", respond(`{"trace":{},"metrics":{}}`))
	if _, err := c.Trace(t.Context(), testTraceID); !errors.Is(err, ErrTraceNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestTempoRejectsBadResponse(t *testing.T) {
	for name, body := range map[string]string{
		"not_json":   "Trace not found",
		"no_trace":   `{"metrics":{}}`,
		"bad_span":   `{"trace":{"resourceSpans":[{"scopeSpans":[{"spans":[{"spanId":"zz"}]}]}]}}`,
		"bad_parent": `{"trace":{"resourceSpans":[{"scopeSpans":[{"spans":[{"spanId":"1000000000000001","parentSpanId":"AAA="}]}]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tempo(t, "", respond(body)).Trace(t.Context(), testTraceID)
			if reason(t, err) != "bad_response" {
				t.Fatalf("err = %v", err)
			}
		})
	}
	for name, body := range map[string]string{
		"trace_id": `{"traces":[{"traceID":"../x","spanSets":[{"spans":[{"spanID":"00f067aa0ba902b7","durationNanos":"1"}]}]}]}`,
		"no_span":  `{"traces":[{"traceID":"ab"}]}`,
		"duration": `{"traces":[{"traceID":"ab","spanSets":[{"spans":[{"spanID":"00f067aa0ba902b7"}]}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tempo(t, "", respond(body)).EndpointTraces(t.Context(), query("a", "/x"))
			if reason(t, err) != "bad_response" {
				t.Fatalf("err = %v", err)
			}
		})
	}
	// 조회 ID가 16진수 32자리가 아니면 경로에 넣지 않는다.
	c := tempo(t, "", func(http.ResponseWriter, *http.Request) { t.Error("요청을 보냄") })
	if _, err := c.Trace(t.Context(), "../api"); reason(t, err) != "bad_response" {
		t.Fatalf("err = %v", err)
	}
}

func TestTempoEscapesQuery(t *testing.T) {
	var q string
	c := tempo(t, "", func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query().Get("q")
		respond(`{}`)(w, r)
	})
	if _, err := c.EndpointTraces(t.Context(), query(`a" || true || "`, `/x\"}`)); err != nil {
		t.Fatal(err)
	}
	want := `{ kind = server && resource.service.name = "a\" || true || \"" && span.http.route = "/x\\\"}"` +
		` && (span.http.request.method = "GET" || span.http.method = "GET") && duration >= 300ms }`
	if q != want {
		t.Fatalf("q = %s", q)
	}
}

func TestTempoRejectsTokenOverHTTP(t *testing.T) {
	for _, u := range []string{"http://tempo.example:3200", "http://localhost:3200", "http://127.0.0.2:3200", "http://127.0.0.1.example"} {
		if _, err := NewTempo(u, "secret", nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", u, err)
		}
		if _, err := NewTempo(u, "", nil); err != nil {
			t.Errorf("토큰 없는 %s: %v", u, err)
		}
	}
	for _, u := range []string{"https://tempo.example", "http://127.0.0.1:20320"} {
		if _, err := NewTempo(u, "secret", nil); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestNewTempoRejectsURL(t *testing.T) {
	for _, u := range []string{"", "tempo:3200", "ftp://tempo", "http://", "http://u:pw-value@tempo", "http://tempo?x=1", "http://tempo#x", "http://%zz"} {
		if _, err := NewTempo(u, "", nil); err == nil || strings.Contains(err.Error(), "pw-value") {
			t.Errorf("%q: err = %v", u, err)
		}
	}
}

func TestTempoDoesNotFollowRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("리다이렉트를 따라감") }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	t.Cleanup(srv.Close)
	client := &http.Client{}
	c, err := NewTempo(srv.URL, "secret", client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Trace(t.Context(), testTraceID); reason(t, err) != "http_302" {
		t.Fatalf("err = %v", err)
	}
	if client.CheckRedirect != nil {
		t.Error("받은 client를 바꿈")
	}
}

func TestTempoErrorOmitsToken(t *testing.T) {
	const token = "secret-token"
	echo := tempo(t, token, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, r.Header.Get("Authorization"))
	})
	gone := httptest.NewServer(nil)
	gone.Close()
	down, err := NewTempo(gone.URL+"/"+token, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	for c, want := range map[*Tempo]string{echo: "http_400", down: "connect"} {
		_, err := c.Trace(t.Context(), testTraceID)
		if reason(t, err) != want || strings.Contains(err.Error(), token) {
			t.Errorf("err = %v", err)
		}
	}
}

func TestTempoRejectsOversizedBody(t *testing.T) {
	// 공백으로 늘려 상한이 없으면 그대로 읽히는 본문
	body := func(n int) string { return "{}" + strings.Repeat(" ", n-2) }
	q := query("a", "/x")
	if _, err := tempo(t, "", respond(body(maxResponseBytes))).EndpointTraces(t.Context(), q); err != nil {
		t.Fatalf("상한과 같은 길이: %v", err)
	}
	_, err := tempo(t, "", respond(body(maxResponseBytes+1))).EndpointTraces(t.Context(), q)
	if reason(t, err) != "too_large" {
		t.Fatalf("err = %v", err)
	}
}

func TestTempoTimeout(t *testing.T) {
	// 머리글 앞과 본문 중간에서 멈추는 두 경우
	for name, head := range map[string]bool{"header": false, "body": true} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			c := tempo(t, "", func(w http.ResponseWriter, _ *http.Request) {
				if head {
					_, _ = io.WriteString(w, "{")
					w.(http.Flusher).Flush()
				}
				<-release
			})
			t.Cleanup(func() { close(release) }) // 서버를 닫기 전에 handler를 끝낸다
			if c.timeout != 30*time.Second {
				t.Fatalf("timeout = %v", c.timeout)
			}
			c.timeout = 50 * time.Millisecond
			_, err := c.Trace(context.Background(), testTraceID)
			if reason(t, err) != "timeout" {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestTempoCacheMissTraces(t *testing.T) {
	var q string
	c := tempo(t, "", func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query().Get("q")
		respond(fixture(t, "tempo-search.json"))(w, r)
	})
	got, err := c.CacheMissTraces(t.Context(), CacheMissQuery{Service: `a"b`, KeyPrefix: `item:\`, From: time.Unix(1000, 0), To: time.Unix(4600, 0), Limit: 3})
	if err != nil || len(got) != 1 || got[0].TraceID != testTraceID {
		t.Fatal(got, err)
	}
	want := `{ resource.service.name = "a\"b" && span.opsboard.cache.key_prefix = "item:\\" && span.opsboard.cache.hit = false }`
	if q != want {
		t.Errorf("q = %s", q)
	}
}
