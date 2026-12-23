// Command demo는 시나리오대로 느려지고 trace를 내는 로컬 데모 서비스다.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/bot-loop/ops-board/local/scenario"
)

// 둘의 합이 종료 시한 5초다.
const (
	drainTimeout = 3 * time.Second
	flushTimeout = 2 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	s, addr, otlp, err := parseArgs(args, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "demo:", err)
		return 2
	}
	if err := serve(ctx, s, addr, otlp, stderr, newHandler); err != nil {
		_, _ = fmt.Fprintln(stderr, "demo:", err)
		return 1
	}
	return 0
}

func parseArgs(args []string, stderr io.Writer) (s scenario.Scenario, addr, otlpHost string, err error) {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("scenario", "", "시나리오 YAML 파일(필수)")
	fs.StringVar(&addr, "addr", "", "들을 주소 127.0.0.1:<포트>(필수)")
	otlp := fs.String("otlp", "", "OTLP HTTP 주소 http://127.0.0.1:<포트>(필수)")
	if err := fs.Parse(args); err != nil {
		return s, "", "", err
	}
	if fs.NArg() > 0 || *file == "" || addr == "" || *otlp == "" {
		return s, "", "", errors.New("--scenario, --addr, --otlp가 모두 필요하고 다른 인자는 받지 않음")
	}
	if err := scenario.CheckLoopback(addr); err != nil {
		return s, "", "", err
	}
	u, err := url.Parse(*otlp)
	if err != nil || u.Scheme != "http" || (u.Path != "" && u.Path != "/") {
		return s, "", "", fmt.Errorf("--otlp는 http://127.0.0.1:<포트> 형식: %q", *otlp)
	}
	if err := scenario.CheckLoopback(u.Host); err != nil {
		return s, "", "", err
	}
	f, err := os.Open(*file)
	if err != nil {
		return s, "", "", err
	}
	defer func() { _ = f.Close() }()
	s, err = scenario.Load(f)
	return s, addr, u.Host, err
}

// build는 엔드포인트 핸들러를 만든다. 테스트는 취소를 늦게 따르는 핸들러로 종료 순서를 본다.
func serve(ctx context.Context, s scenario.Scenario, addr, otlpHost string, stderr io.Writer,
	build func(scenario.Scenario, trace.Tracer) http.Handler) error {
	var mu sync.Mutex
	logf := func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintf(stderr, format+"\n", a...)
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { logf("demo: otel: %v", err) }))

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()

	// 환경 변수 OTEL_EXPORTER_OTLP_*가 루프백 밖을 가리켜도 쓰지 않도록 주소와 경로를 모두 정한다.
	exporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpoint(otlpHost),
		otlptracehttp.WithURLPath("/v1/traces"),
		otlptracehttp.WithInsecure(),
		// 기본 재시도는 1분이라 종료 시한 안에 원래 오류가 보이지 않는다.
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{
			Enabled: true, InitialInterval: 200 * time.Millisecond,
			MaxInterval: 500 * time.Millisecond, MaxElapsedTime: time.Second,
		}),
	)
	if err != nil {
		return err
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", s.Service))),
	)

	// 연결을 끊은 뒤에도 핸들러는 잠시 더 돈다.
	handler, stopHandler := gated(build(s, provider.Tracer("ops-board/local/demo")))
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: handler}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	logf("demo: listening on %s", listener.Addr())

	var serveErr error
	select {
	case serveErr = <-served:
	case <-ctx.Done():
	}

	drain, cancelDrain := context.WithTimeout(context.Background(), drainTimeout)
	defer cancelDrain()
	if err := srv.Shutdown(drain); err != nil {
		// 남은 연결을 끊으면 요청 context가 취소되어 처리 중인 span이 끝난다.
		logf("demo: 처리 중인 요청을 끊음: %v", err)
		_ = srv.Close()
	}
	// 핸들러가 span을 끝낸 뒤에 내보낸다.
	stopHandler()

	flush, cancelFlush := context.WithTimeout(context.Background(), flushTimeout)
	defer cancelFlush()
	if err := provider.Shutdown(flush); err != nil {
		return errors.Join(serveErr, fmt.Errorf("남은 span 내보내기: %w", err))
	}
	return serveErr
}

// gated는 next를 감싼다. stop은 처리 중인 요청이 끝날 때까지 기다리고, 그 뒤의 요청에는 503을 낸다.
func gated(next http.Handler) (h http.Handler, stop func()) {
	var gate sync.RWMutex
	stopped := false
	h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gate.RLock()
		defer gate.RUnlock()
		if stopped {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
	return h, func() {
		gate.Lock()
		defer gate.Unlock()
		stopped = true
	}
}

func newHandler(s scenario.Scenario, tracer trace.Tracer) http.Handler {
	mux := http.NewServeMux()
	for _, e := range s.Endpoints {
		var requests atomic.Int64
		mux.HandleFunc(e.Method+" "+e.Route, func(w http.ResponseWriter, r *http.Request) {
			ctx, span := tracer.Start(r.Context(), e.Method+" "+e.Route,
				trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(
					attribute.String("http.request.method", r.Method),
					attribute.String("http.route", e.Route),
					attribute.String("url.path", r.URL.Path),
					attribute.String("url.scheme", "http"),
				))
			defer span.End()

			status := http.StatusOK
			if err := work(ctx, tracer, e, requests.Add(1)); err != nil {
				status = http.StatusServiceUnavailable
				span.SetStatus(codes.Error, err.Error())
			}
			span.SetAttributes(attribute.Int("http.response.status_code", status))
			w.WriteHeader(status)
		})
	}
	return mux
}

// work는 n번째 요청의 일을 시간으로 흉내 낸다. 요청이 취소되면 오류를 돌려준다.
func work(ctx context.Context, tracer trace.Tracer, e scenario.Endpoint, n int64) error {
	if err := sleep(ctx, e.SelfMS); err != nil {
		return err
	}
	if e.Calls != nil {
		if err := call(ctx, tracer, *e.Calls); err != nil {
			return err
		}
	}
	if c := e.Cache; c != nil {
		hit := n%int64(c.MissEvery) != 0
		ctx, span := tracer.Start(ctx, "cache.get_or_load", trace.WithAttributes(
			attribute.String("opsboard.cache.key_prefix", c.KeyPrefix),
			attribute.Bool("opsboard.cache.hit", hit),
		))
		defer span.End()
		ms := c.HitMS
		if !hit {
			ms = c.MissMS
		}
		return sleep(ctx, ms)
	}
	return nil
}

func call(ctx context.Context, tracer trace.Tracer, c scenario.Calls) error {
	one := func() error {
		ctx, span := tracer.Start(ctx, c.Name,
			trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(attribute.String("server.address", c.Peer)))
		defer span.End()
		return sleep(ctx, c.EachMS)
	}
	if !c.Parallel {
		for range c.Count {
			if err := one(); err != nil {
				return err
			}
		}
		return nil
	}
	errs := make([]error, c.Count)
	var wg sync.WaitGroup
	for i := range c.Count {
		wg.Go(func() { errs[i] = one() })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func sleep(ctx context.Context, ms int) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Duration(ms) * time.Millisecond):
		return nil
	}
}
