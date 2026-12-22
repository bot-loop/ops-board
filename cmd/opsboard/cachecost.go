package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/export"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

const cacheCostSchema = "ops-board.cache_cost.v1"

type cacheCostOptions struct {
	db, rules, owners, from, to, tempo, out string
	top                                     int
	timeout                                 time.Duration
}

type cacheCostOutput struct {
	Schema   string         `json:"schema"`
	From     string         `json:"from"`
	To       string         `json:"to"`
	Rejected cacheRejected  `json:"rejected"`
	Prefixes []outputPrefix `json:"prefixes"`
}

type cacheRejected struct {
	NoService int64 `json:"no_service"`
	BadPrefix int64 `json:"bad_prefix"`
	NoHit     int64 `json:"no_hit"`
	KeyLimit  int64 `json:"key_limit"`
}

type outputPrefix struct {
	Service      string       `json:"service"`
	KeyPrefix    string       `json:"key_prefix"`
	Hits         int64        `json:"hits"`
	Misses       int64        `json:"misses"`
	CostMS       float64      `json:"cost_ms"`
	HitBaseline  string       `json:"hit_baseline"`
	Repository   *string      `json:"repository"` // 대응이 없으면 null
	Path         *string      `json:"path"`
	CriticalPath outputOnPath `json:"critical_path"`
	Hours        []outputHour `json:"hours"`
}

type outputOnPath struct {
	Status  evidence.Status `json:"status"`
	Checked int             `json:"checked"`
	OnPath  int             `json:"on_path"`
}

type outputHour struct {
	Start  string  `json:"window_start"`
	Hits   int64   `json:"hits"`
	Misses int64   `json:"misses"`
	CostMS float64 `json:"cost_ms"`
}

func cacheCost(ctx context.Context, args []string, e env) int {
	var o cacheCostOptions
	fs := flag.NewFlagSet("cache-cost", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.db, "db", "", "sketch 저장소 파일")
	fs.StringVar(&o.rules, "rules", "", "규칙 파일. 표본 수를 읽는다")
	fs.StringVar(&o.owners, "owners", "", "접두사와 저장소의 대응 파일")
	fs.StringVar(&o.from, "from", "", "범위의 시작(RFC3339 정시)")
	fs.StringVar(&o.to, "to", "", "범위의 끝(RFC3339 정시, 닫힌 창)")
	fs.IntVar(&o.top, "top", 10, "임계 경로를 확인할 상위 접두사 수")
	fs.StringVar(&o.tempo, "tempo", "", "표본 trace를 읽을 Tempo 주소. 없으면 임계 경로를 확인하지 않는다")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.db == "" || o.rules == "" || o.owners == "" || o.from == "" || o.to == "" || o.top < 1 || o.timeout <= 0 {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	code, err := writeCacheCost(ctx, o, e)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
	}
	return code
}

// writeCacheCost는 종료 코드를 돌려준다. 오류가 있으면 결과를 쓰지 않은 것이다.
func writeCacheCost(ctx context.Context, o cacheCostOptions, e env) (int, error) {
	rule, err := loadRule(o.rules)
	if err != nil {
		return exitUsage, err
	}
	owners, err := loadOwners(o.owners)
	if err != nil {
		return exitUsage, err
	}
	from, errFrom := time.Parse(time.RFC3339, o.from)
	to, errTo := time.Parse(time.RFC3339, o.to)
	if err := errors.Join(errFrom, errTo); err != nil {
		return exitUsage, fmt.Errorf("--from, --to: %w", err)
	}
	if closed := export.LastClosed(e.Now(), export.DefaultGrace); to.After(closed) {
		return exitUsage, fmt.Errorf("%w: --to는 닫힌 창의 끝 %s 이하", sketch.ErrBadRange, stamp(closed))
	}
	var traces evidence.Source
	if o.tempo != "" {
		t, err := evidence.NewTempo(o.tempo, e.Getenv("OPSBOARD_TEMPO_TOKEN"), nil)
		if err != nil {
			return exitUsage, err
		}
		traces = t
	}
	// sketch.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 저장소가 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.db); err != nil {
		return exitFail, fmt.Errorf("저장소 파일: %w", err)
	}
	store, err := sketch.Open(ctx, o.db, sketch.DefaultConfig())
	if err != nil {
		return exitFail, err
	}
	windows, stats, err := store.CacheWindows(ctx, from, to)
	if err = errors.Join(err, store.Close()); err != nil {
		if errors.Is(err, sketch.ErrBadRange) {
			return exitUsage, err
		}
		return exitFail, err
	}

	out := cacheCostOutput{Schema: cacheCostSchema, From: stamp(from), To: stamp(to), Prefixes: []outputPrefix{}}
	var received int64
	for _, s := range stats {
		received += s.Received
		out.Rejected.NoService += s.NoService
		out.Rejected.BadPrefix += s.BadPrefix
		out.Rejected.NoHit += s.NoHit
		out.Rejected.KeyLimit += s.KeyLimit
	}
	if received == 0 {
		_, _ = fmt.Fprintln(e.Stderr, "캐시 span 없음")
	}
	for i, c := range evidence.RankCache(windows) {
		p := outputPrefix{
			Service: c.Service, KeyPrefix: c.KeyPrefix, Hits: c.Hits, Misses: c.Misses, CostMS: c.CostMS, HitBaseline: c.HitBaseline,
		}
		if w, ok := owners.Find(c.Service, c.KeyPrefix); ok {
			p.Repository, p.Path = &w.Repository, &w.Path
		}
		for _, h := range c.Hours {
			p.Hours = append(p.Hours, outputHour{Start: stamp(h.Start), Hits: h.Hits, Misses: h.Misses, CostMS: h.CostMS})
		}
		q := evidence.CacheMissQuery{Service: c.Service, KeyPrefix: c.KeyPrefix, From: from, To: to, Limit: rule.Evidence.SampleTraces}
		if p.CriticalPath, err = missOnPath(ctx, traces, q, i < o.top, e.Stderr); err != nil {
			return exitFail, err
		}
		out.Prefixes = append(out.Prefixes, p)
	}
	if err := emit(o.out, out, e.Stdout); err != nil {
		return exitFail, err
	}
	return exitOK, nil
}

// missOnPath는 조회 실패를 경고와 unavailable로 남긴다. 전체 시간 제한을 넘긴 것만 오류다.
func missOnPath(ctx context.Context, src evidence.Source, q evidence.CacheMissQuery, inTop bool, stderr io.Writer) (outputOnPath, error) {
	switch {
	case src == nil:
		return outputOnPath{Status: evidence.StatusNotRequested}, nil
	case !inTop:
		return outputOnPath{Status: evidence.StatusSkipped}, nil
	}
	got, err := evidence.MissOnPath(ctx, src, q)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return outputOnPath{}, fmt.Errorf("임계 경로 확인 중단: %w", ctxErr)
	}
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "경고: %s %s의 임계 경로를 확인하지 못함: %v\n", q.Service, q.KeyPrefix, err)
		return outputOnPath{Status: evidence.StatusUnavailable}, nil
	case got.Checked == 0:
		return outputOnPath{Status: evidence.StatusNoSample}, nil
	}
	return outputOnPath{Status: evidence.StatusOK, Checked: got.Checked, OnPath: got.OnPath}, nil
}

func loadOwners(path string) (rules.Owners, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Owners{}, fmt.Errorf("대응 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadOwners(f)
}
