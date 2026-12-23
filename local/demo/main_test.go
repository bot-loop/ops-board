package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/bot-loop/ops-board/local/scenario"
)

// serveOnce는 엔드포인트 하나짜리 핸들러를 requests번 부르고 끝난 span을 돌려준다.
func serveOnce(t *testing.T, e scenario.Endpoint, path string, requests int) []sdktrace.ReadOnlySpan {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	h := newHandler(scenario.Scenario{Service: "s", Endpoints: []scenario.Endpoint{e}}, provider.Tracer("test"))
	for range requests {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(e.Method, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
	}
	return recorder.Ended()
}

func attrs(s sdktrace.ReadOnlySpan) map[string]any {
	m := map[string]any{}
	for _, a := range s.Attributes() {
		m[string(a.Key)] = a.Value.AsInterface()
	}
	return m
}

func ofKind(spans []sdktrace.ReadOnlySpan, kind trace.SpanKind) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range spans {
		if s.SpanKind() == kind {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b sdktrace.ReadOnlySpan) int { return a.StartTime().Compare(b.StartTime()) })
	return out
}

func TestDemoServerSpan(t *testing.T) {
	spans := serveOnce(t, scenario.Endpoint{Method: "GET", Route: "/orders/{id}", SelfMS: 20}, "/orders/7", 1)
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	s := spans[0]
	if s.Name() != "GET /orders/{id}" || s.SpanKind() != trace.SpanKindServer {
		t.Errorf("name=%q kind=%v", s.Name(), s.SpanKind())
	}
	if d := s.EndTime().Sub(s.StartTime()); d < 20*time.Millisecond {
		t.Errorf("duration = %v", d)
	}
	want := map[string]any{
		"http.request.method": "GET", "http.route": "/orders/{id}", "url.path": "/orders/7",
		"url.scheme": "http", "http.response.status_code": int64(200),
	}
	got := attrs(s)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, 기대 %v", k, got[k], v)
		}
	}
}

func callEndpoint(parallel bool) scenario.Endpoint {
	return scenario.Endpoint{Method: "GET", Route: "/a", Calls: &scenario.Calls{
		Peer: "inventory", Name: "GET /stock/{id}", Count: 3, EachMS: 100, Parallel: parallel,
	}}
}

func clientSpans(t *testing.T, parallel bool) []sdktrace.ReadOnlySpan {
	t.Helper()
	spans := serveOnce(t, callEndpoint(parallel), "/a", 1)
	server := ofKind(spans, trace.SpanKindServer)
	calls := ofKind(spans, trace.SpanKindClient)
	if len(server) != 1 || len(calls) != 3 {
		t.Fatalf("server=%d client=%d", len(server), len(calls))
	}
	for _, c := range calls {
		if c.Parent().SpanID() != server[0].SpanContext().SpanID() {
			t.Error("호출 span의 부모가 서버 span이 아님")
		}
		if c.Name() != "GET /stock/{id}" || attrs(c)["server.address"] != "inventory" {
			t.Errorf("name=%q attrs=%v", c.Name(), attrs(c))
		}
	}
	return calls
}

func TestDemoSequentialCallsDoNotOverlap(t *testing.T) {
	calls := clientSpans(t, false)
	for i := 1; i < len(calls); i++ {
		if calls[i].StartTime().Before(calls[i-1].EndTime()) {
			t.Errorf("%d번째 호출이 앞 호출과 겹침", i+1)
		}
	}
}

func TestDemoParallelCallsOverlap(t *testing.T) {
	calls := clientSpans(t, true)
	lastStart := calls[len(calls)-1].StartTime()
	for _, c := range calls {
		if !lastStart.Before(c.EndTime()) {
			t.Error("모든 호출이 동시에 진행 중인 구간이 없음")
		}
	}
}

func TestDemoCacheMissEveryNth(t *testing.T) {
	e := scenario.Endpoint{Method: "GET", Route: "/items/{id}", Cache: &scenario.Cache{
		KeyPrefix: "item:", MissEvery: 3, MissMS: 20,
	}}
	var hits []bool
	for _, s := range ofKind(serveOnce(t, e, "/items/1", 7), trace.SpanKindInternal) {
		a := attrs(s)
		hit, ok := a["opsboard.cache.hit"].(bool)
		if !ok || s.Name() != "cache.get_or_load" || a["opsboard.cache.key_prefix"] != "item:" {
			t.Fatalf("name=%q attrs=%v", s.Name(), a)
		}
		if d := s.EndTime().Sub(s.StartTime()); !hit && d < 20*time.Millisecond {
			t.Errorf("미스 span 길이 = %v", d)
		}
		hits = append(hits, hit)
	}
	if want := []bool{true, true, false, true, true, false, true}; !slices.Equal(hits, want) {
		t.Errorf("hit = %v, 기대 %v", hits, want)
	}
}

func TestDemoCanceledRequestIsError(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	h := newHandler(scenario.Scenario{Service: "s", Endpoints: []scenario.Endpoint{callEndpoint(true)}}, provider.Tracer("test"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/a", nil).WithContext(ctx))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d", w.Code)
	}
	server := ofKind(recorder.Ended(), trace.SpanKindServer)
	if len(server) != 1 || attrs(server[0])["http.response.status_code"] != int64(503) {
		t.Fatalf("server spans = %d", len(server))
	}
}

func writeScenario(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scenario.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const slowScenario = "service: s\nendpoints:\n  - {method: GET, route: /fast}\n  - {method: GET, route: /slow, self_ms: 60000}\n"

// start는 run을 띄우고 들은 주소, 종료 함수, 나머지 stderr를 돌려준다.
func start(t *testing.T, otlp string) (base string, stop func() (int, string)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	done := make(chan int, 1)
	file := writeScenario(t, slowScenario)
	go func() {
		done <- run(ctx, []string{"--scenario", file, "--addr", "127.0.0.1:0", "--otlp", otlp}, w)
		_ = w.Close()
	}()
	br := bufio.NewReader(r)
	line, err := br.ReadString('\n')
	_, addr, ok := strings.Cut(strings.TrimSpace(line), "listening on ")
	if err != nil || !ok {
		cancel()
		t.Fatalf("첫 줄 = %q, %v", line, err)
	}
	rest := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(br)
		rest <- string(b)
	}()
	return "http://" + addr, func() (int, string) {
		cancel()
		select {
		case code := <-done:
			return code, <-rest
		case <-time.After(10 * time.Second):
			t.Fatal("run이 끝나지 않음")
			return 0, ""
		}
	}
}

func get(t *testing.T, url string) int {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func TestRunFlushesSpansOnStop(t *testing.T) {
	var mu sync.Mutex
	var received strings.Builder // "경로 본문"
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		received.WriteString(r.URL.Path + " " + string(body))
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://192.0.2.1:4318/other")

	base, stop := start(t, collector.URL)
	if code := get(t, base+"/fast"); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	// 끝나지 않는 요청이 있어도 종료 시한 안에 끝나야 한다.
	slow := make(chan struct{})
	go func() {
		defer close(slow)
		if res, err := http.Get(base + "/slow"); err == nil {
			_ = res.Body.Close()
		}
	}()
	time.Sleep(200 * time.Millisecond)
	began := time.Now()
	code, stderr := stop()
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("종료에 %v", d)
	}
	<-slow
	mu.Lock()
	defer mu.Unlock()
	// protobuf 본문에는 span 이름이 그대로 들어 있다.
	for _, want := range []string{"/v1/traces ", "GET /fast", "GET /slow"} {
		if !strings.Contains(received.String(), want) {
			t.Errorf("Collector가 %q를 받지 못함", want)
		}
	}
}

func TestRunKeepsServingWithoutCollector(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	base, stop := start(t, closed.URL)
	for range 2 {
		if code := get(t, base+"/fast"); code != http.StatusOK {
			t.Fatalf("status = %d", code)
		}
	}
	code, stderr := stop()
	if code != 0 || !strings.Contains(stderr, "demo: otel: ") || !strings.Contains(stderr, "connection refused") {
		t.Errorf("exit = %d, stderr = %s", code, stderr)
	}
}

func TestRunExitCodes(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	good := writeScenario(t, slowScenario)
	bad := writeScenario(t, "service: s\nunknown: 1\n")
	args := func(file, addr, otlp string) []string {
		return []string{"--scenario", file, "--addr", addr, "--otlp", otlp}
	}
	const addr, otlp = "127.0.0.1:0", "http://127.0.0.1:20318"
	tests := []struct {
		name, want string
		args       []string
		code       int
	}{
		{"missing_args", "필요", []string{"--addr", addr}, 2},
		{"extra_arg", "필요", append(args(good, addr, otlp), "more"), 2},
		{"addr_all_interfaces", "127.0.0.1", args(good, "0.0.0.0:0", otlp), 2},
		{"otlp_remote", "127.0.0.1", args(good, addr, "http://192.0.2.1:4318"), 2},
		{"otlp_userinfo", "127.0.0.1", args(good, addr, "http://127.0.0.1:1@192.0.2.1:4318"), 2},
		{"otlp_https", "형식", args(good, addr, "https://127.0.0.1:20318"), 2},
		{"missing_file", "no such file", args(good+".none", addr, otlp), 2},
		{"bad_scenario", "unknown", args(bad, addr, otlp), 2},
		{"port_in_use", "address already in use", args(good, busy.Addr().String(), otlp), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr strings.Builder
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if code := run(ctx, tt.args, &stderr); code != tt.code {
				t.Errorf("exit = %d, 기대 %d", code, tt.code)
			}
			if !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("stderr = %q", stderr.String())
			}
		})
	}
}

// 끊긴 뒤에도 도는 핸들러가 있으면 serve는 내보내기 전에 기다려야 한다. 핸들러가 span을 끝내는 때를 테스트가 정한다.
func TestServeWaitsForHandlerBeforeFlush(t *testing.T) {
	var mu sync.Mutex
	var received strings.Builder
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		received.Write(body)
	}))
	defer collector.Close()

	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	build := func(_ scenario.Scenario, tracer trace.Tracer) http.Handler {
		return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, span := tracer.Start(r.Context(), "GET /held")
			defer span.End()
			close(entered)
			<-r.Context().Done()
			close(canceled)
			<-release
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, w := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- serve(ctx, scenario.Scenario{Service: "s"}, "127.0.0.1:0", strings.TrimPrefix(collector.URL, "http://"), w, build)
		_ = w.Close()
	}()
	br := bufio.NewReader(r)
	line, err := br.ReadString('\n')
	_, addr, ok := strings.Cut(strings.TrimSpace(line), "listening on ")
	if err != nil || !ok {
		t.Fatalf("첫 줄 = %q, %v", line, err)
	}
	go func() { _, _ = io.Copy(io.Discard, br) }()
	go func() {
		if res, err := http.Get("http://" + addr + "/held"); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-entered
	cancel()
	// drainTimeout이 지나 연결을 끊은 뒤다.
	<-canceled
	select {
	case err := <-served:
		t.Fatalf("핸들러가 끝나기 전에 serve가 끝남: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(received.String(), "GET /held") {
		t.Error("Collector가 끊긴 요청의 span을 받지 못함")
	}
}

// 끊긴 요청의 핸들러가 span을 끝내기 전에 내보내면 그 span이 빠진다.
func TestDemoStopWaitsForHandlers(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	h, stop := gated(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	}))
	request := func() int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		return w.Code
	}
	served := make(chan int, 1)
	go func() { served <- request() }()
	<-entered
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	select {
	case <-stopped:
		t.Error("처리 중인 요청이 있는데 stop이 끝남")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-stopped
	if code := <-served; code != http.StatusOK {
		t.Errorf("처리 중이던 요청 = %d", code)
	}
	// 핸들러를 다시 부르면 닫은 entered를 또 닫아 패닉이 난다.
	if code := request(); code != http.StatusServiceUnavailable {
		t.Errorf("stop 뒤의 요청 = %d", code)
	}
}
