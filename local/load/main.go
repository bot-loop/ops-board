// Command load는 시나리오의 엔드포인트를 차례로 부르는 부하 생성기다.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bot-loop/ops-board/local/scenario"
)

const (
	maxRPS         = 1000
	requestTimeout = 2 * time.Minute
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// 첫 신호는 새 요청을 멈추고, 두 번째 신호는 바로 끝낸다.
	context.AfterFunc(ctx, stop)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

type options struct {
	scenario scenario.Scenario
	target   string
	total    int
	interval time.Duration
}

type result struct{ requests, failures int }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := parseArgs(args, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "load:", err)
		return 2
	}
	results := send(ctx, o, stderr)
	code := 0
	for i, e := range o.scenario.Endpoints {
		r := results[i]
		if _, err := fmt.Fprintf(stdout, "%s %s requests=%d failures=%d\n", e.Method, e.Route, r.requests, r.failures); err != nil {
			_, _ = fmt.Fprintln(stderr, "load:", err)
			return 1
		}
		if r.failures > 0 {
			code = 1
		}
	}
	return code
}

func parseArgs(args []string, stderr io.Writer) (options, error) {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("scenario", "", "시나리오 YAML 파일(필수)")
	target := fs.String("target", "", "데모 주소 http://127.0.0.1:<포트>(필수)")
	rps := fs.Int("rps", 0, "초당 요청 수 1~1000(필수)")
	duration := fs.Duration("duration", 0, "보내는 시간(필수)")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 || *file == "" || *target == "" || *rps == 0 || *duration == 0 {
		return options{}, errors.New("--scenario, --target, --rps, --duration이 모두 필요하고 다른 인자는 받지 않음")
	}
	if *rps < 0 || *rps > maxRPS || *duration < 0 || *duration > 24*time.Hour {
		return options{}, errors.New("--rps는 1~1000, --duration은 24h 이하의 양수")
	}
	total := int(duration.Seconds() * float64(*rps))
	if total < 1 {
		return options{}, errors.New("--rps와 --duration으로 보낼 요청이 하나도 없음")
	}
	u, err := url.Parse(*target)
	if err != nil || u.Scheme != "http" || (u.Path != "" && u.Path != "/") {
		return options{}, fmt.Errorf("--target은 http://127.0.0.1:<포트> 형식: %q", *target)
	}
	if err := scenario.CheckLoopback(u.Host); err != nil {
		return options{}, err
	}
	f, err := os.Open(*file)
	if err != nil {
		return options{}, err
	}
	defer func() { _ = f.Close() }()
	s, err := scenario.Load(f)
	if err != nil {
		return options{}, err
	}
	return options{scenario: s, target: "http://" + u.Host, total: total, interval: time.Second / time.Duration(*rps)}, nil
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// path는 라우트의 {이름}을 n으로 바꾼다. {$}는 지운다.
func path(route string, n int) string {
	return wildcard.ReplaceAllStringFunc(route, func(w string) string {
		if strings.HasPrefix(w, "{$") {
			return ""
		}
		return strconv.Itoa(n)
	})
}

// send는 응답을 기다리지 않고 일정한 간격으로 요청을 보낸 뒤 모두 끝나면 돌려준다.
func send(ctx context.Context, o options, stderr io.Writer) []result {
	client := &http.Client{
		Timeout: requestTimeout,
		// 루프백 밖으로 따라가지 않는다. 3xx 응답은 실패로 센다.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()

	endpoints := o.scenario.Endpoints
	results := make([]result, len(endpoints))
	var mu sync.Mutex
	var wg sync.WaitGroup
	began := time.Now()
	for n := range o.total {
		select {
		case <-ctx.Done():
		case <-time.After(time.Until(began.Add(time.Duration(n) * o.interval))):
		}
		if ctx.Err() != nil {
			break
		}
		i := n % len(endpoints)
		e := endpoints[i]
		results[i].requests++
		target := o.target + path(e.Route, results[i].requests)
		wg.Go(func() {
			// 중단해도 이미 보낸 요청의 결과는 받는다.
			err := request(context.WithoutCancel(ctx), client, e.Method, target)
			if err == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			results[i].failures++
			_, _ = fmt.Fprintln(stderr, "load:", err)
		})
	}
	wg.Wait()
	return results
}

func request(ctx context.Context, client *http.Client, method, target string) error {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return fmt.Errorf("%s %s: %w", method, target, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("%s %s: %s", method, target, res.Status)
	}
	return nil
}
