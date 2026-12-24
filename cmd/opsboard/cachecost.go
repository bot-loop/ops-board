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
	"github.com/bot-loop/ops-board/internal/backend"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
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
	Reason  string          `json:"reason,omitempty"` // 연속 실패로 조회하지 않은 aborted, --timeout에 닿은 timeout에만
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
	var rec recordFlags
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
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.db == "" || o.rules == "" || o.owners == "" || o.from == "" || o.to == "" || o.top < 1 || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	p, err := prepareCacheCost(o, e)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("cache-cost")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run.TaskKey, run.RuleID, run.RuleVersion = "cache-cost:"+stamp(p.from)+"/"+stamp(p.to), p.rule.ID, p.rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		return rankCacheCost(ctx, o, p, e)
	})
}

// cacheCostPlan은 실행 전에 인자와 규칙 파일에서 정한 것이다.
type cacheCostPlan struct {
	rule     rules.Slow
	owners   rules.Owners
	traces   evidence.Source
	from, to time.Time
}

// prepareCacheCost의 오류는 모두 인자나 규칙 파일의 오류다.
func prepareCacheCost(o cacheCostOptions, e env) (p cacheCostPlan, err error) {
	if p.rule, err = loadRule(o.rules); err != nil {
		return p, err
	}
	if p.owners, err = loadOwners(o.owners); err != nil {
		return p, err
	}
	var errFrom, errTo error
	p.from, errFrom = time.Parse(time.RFC3339, o.from)
	p.to, errTo = time.Parse(time.RFC3339, o.to)
	if err := errors.Join(errFrom, errTo); err != nil {
		return p, fmt.Errorf("--from, --to: %w", err)
	}
	if closed := export.LastClosed(e.Now(), export.DefaultGrace); p.to.After(closed) {
		return p, fmt.Errorf("%w: --to는 닫힌 창의 끝 %s 이하", sketch.ErrBadRange, stamp(closed))
	}
	if o.tempo != "" {
		t, err := evidence.NewTempo(o.tempo, e.Getenv("OPSBOARD_TEMPO_TOKEN"), nil)
		if err != nil {
			return p, err
		}
		p.traces = t
	}
	return p, nil
}

// rankCacheCost는 순위를 계산해 결과를 만든다. 결과는 쓰지 않는다.
func rankCacheCost(ctx context.Context, o cacheCostOptions, p cacheCostPlan, e env) (outcome, error) {
	fail := func(code int, err error) (outcome, error) { return outcome{code: code}, err }
	// sketch.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 저장소가 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.db); err != nil {
		return fail(exitFail, fmt.Errorf("저장소 파일: %w", err))
	}
	store, err := sketch.Open(ctx, o.db, sketch.DefaultConfig())
	if err != nil {
		return fail(exitFail, err)
	}
	windows, stats, err := store.CacheWindows(ctx, p.from, p.to)
	if err = errors.Join(err, store.Close()); err != nil {
		if errors.Is(err, sketch.ErrBadRange) {
			return fail(exitUsage, err)
		}
		return fail(exitFail, err)
	}

	out := cacheCostOutput{Schema: cacheCostSchema, From: stamp(p.from), To: stamp(p.to), Prefixes: []outputPrefix{}}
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
	failures := 0
	for i, c := range evidence.RankCache(windows) {
		row := outputPrefix{
			Service: c.Service, KeyPrefix: c.KeyPrefix, Hits: c.Hits, Misses: c.Misses, CostMS: c.CostMS, HitBaseline: c.HitBaseline,
		}
		if w, ok := p.owners.Find(c.Service, c.KeyPrefix); ok {
			row.Repository, row.Path = &w.Repository, &w.Path
		}
		for _, h := range c.Hours {
			row.Hours = append(row.Hours, outputHour{Start: stamp(h.Start), Hits: h.Hits, Misses: h.Misses, CostMS: h.CostMS})
		}
		q := evidence.CacheMissQuery{Service: c.Service, KeyPrefix: c.KeyPrefix, From: p.from, To: p.to, Limit: p.rule.Evidence.SampleTraces}
		if row.CriticalPath, err = missOnPath(ctx, p.traces, q, i < o.top, failures >= maxEvidenceFailures, e.Stderr); err != nil {
			return fail(exitFail, err)
		}
		if row.CriticalPath.Status == evidence.StatusUnavailable {
			failures++
		} else {
			failures = 0
		}
		out.Prefixes = append(out.Prefixes, row)
	}
	body, err := encode(out)
	if err != nil {
		return fail(exitFail, err)
	}
	return outcome{code: exitOK, body: body, counts: summarizeCacheCost(out),
		timedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}, nil
}

// summarizeCacheCost는 실행 기록에 남길 수다.
func summarizeCacheCost(out cacheCostOutput) map[string]int64 {
	counts := map[string]int64{"prefixes": int64(len(out.Prefixes)), "unmapped": 0, "evidence_missing": 0}
	for _, p := range out.Prefixes {
		if p.Repository == nil {
			counts["unmapped"]++
		}
		if p.CriticalPath.Status != evidence.StatusOK {
			counts["evidence_missing"]++
		}
	}
	return counts
}

// missOnPath는 조회 실패를 경고와 unavailable로 남긴다. 취소만 오류다.
// 전체 시간 제한에 닿으면 이미 계산한 순위를 버리지 않도록 unavailable(timeout)로 남긴다. 닿은 뒤에는 조회하지 않는다.
// abort면 조회하지 않고 unavailable(aborted)로 남긴다.
func missOnPath(ctx context.Context, src evidence.Source, q evidence.CacheMissQuery, inTop, abort bool, stderr io.Writer) (outputOnPath, error) {
	unavailable := func(reason string) (outputOnPath, error) {
		_, _ = fmt.Fprintf(stderr, "경고: %s %s의 임계 경로를 확인하지 못함: %s\n", q.Service, q.KeyPrefix, reason)
		return outputOnPath{Status: evidence.StatusUnavailable, Reason: reason}, nil
	}
	switch {
	case src == nil:
		return outputOnPath{Status: evidence.StatusNotRequested}, nil
	case !inTop:
		return outputOnPath{Status: evidence.StatusSkipped}, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return unavailable(backend.ReasonTimeout)
	case abort:
		return unavailable(reasonAborted)
	}
	got, err := evidence.MissOnPath(ctx, src, q)
	ctxErr := ctx.Err()
	switch {
	case errors.Is(ctxErr, context.Canceled):
		return outputOnPath{}, fmt.Errorf("임계 경로 확인 중단: %w", ctxErr)
	case err != nil && ctxErr != nil:
		return unavailable(backend.ReasonTimeout)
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
