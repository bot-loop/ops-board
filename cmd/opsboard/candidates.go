package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/export"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

const candidatesSchema = "ops-board.slow_candidates.v1"

type candidatesOptions struct {
	db, rules, date, stateDB, known, out, tempo string
	timeout                                     time.Duration
}

type candidatesOutput struct {
	Schema        string           `json:"schema"`
	Date          string           `json:"date"`
	AsOf          string           `json:"as_of"`
	Rule          outputRule       `json:"rule"`
	Collected     bool             `json:"collected"`
	EmptyHours    []string         `json:"empty_hours"`
	KeyLimitHours []string         `json:"key_limit_hours"`
	KnownIssues   outputKnown      `json:"known_issues"`
	Candidates    []outputEndpoint `json:"candidates"`
	Excluded      []outputExcluded `json:"excluded"`
	Undecided     int              `json:"undecided"`
	Stopped       []outputStopped  `json:"stopped"`
}

type outputRule struct {
	ID           string    `json:"id"`
	Version      string    `json:"version"`
	LevelsMS     []float64 `json:"levels_ms"`
	LookbackDays int       `json:"lookback_days"`
	MinSlowDays  int       `json:"min_slow_days"`
}

type outputKnown struct {
	Checked bool   `json:"checked"`
	AsOf    string `json:"as_of,omitempty"`
}

type outputEndpoint struct {
	ID          string      `json:"endpoint_id"`
	Service     string      `json:"service"`
	Method      string      `json:"method"`
	Route       string      `json:"route"`
	LevelMS     float64     `json:"level_ms"`
	SlowDays    int         `json:"slow_days"`
	UnknownDays int         `json:"unknown_days"`
	SlowHours   int         `json:"slow_hours"`
	Days        []rules.Day `json:"days"`
	Fingerprint string      `json:"fingerprint"`
	State       string      `json:"state"`
	New         bool        `json:"new"`      // 이 날짜에 처음 나온 후보
	Returned    bool        `json:"returned"` // 이 날짜에 되돌아온 후보
	ReturnCount int         `json:"return_count"`

	Evidence evidence.Evidence `json:"evidence"`
}

type outputExcluded struct {
	ID     string `json:"endpoint_id"`
	Reason string `json:"reason"`
	Ref    string `json:"ref,omitempty"` // suppressed에는 없음
}

type outputStopped struct {
	ID              string `json:"endpoint_id"`
	LastRequestHour string `json:"last_request_hour"`
	ActiveDays      int    `json:"active_days"`
}

func candidates(ctx context.Context, args []string, e env) int {
	var o candidatesOptions
	fs := flag.NewFlagSet("candidates", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.db, "db", "", "sketch 저장소 파일")
	fs.StringVar(&o.rules, "rules", "", "규칙 파일")
	fs.StringVar(&o.date, "date", "", "판정할 현지 날짜 또는 latest")
	fs.StringVar(&o.stateDB, "state-db", "", "후보 상태 저장소 파일. 없으면 만든다")
	fs.StringVar(&o.known, "known", "", "이미 이슈가 있는 엔드포인트 파일")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.StringVar(&o.tempo, "tempo", "", "표본 trace를 읽을 Tempo 주소. 없으면 근거를 붙이지 않는다")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.db == "" || o.rules == "" || o.date == "" || o.stateDB == "" || o.timeout <= 0 {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	code, err := writeCandidates(ctx, o, e)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
	}
	return code
}

// writeCandidates는 종료 코드를 돌려준다. 오류가 있으면 결과를 쓰지 않은 것이다.
func writeCandidates(ctx context.Context, o candidatesOptions, e env) (int, error) {
	rule, err := loadRule(o.rules)
	if err != nil {
		return exitUsage, err
	}
	var traces evidence.Source
	if o.tempo != "" {
		t, err := evidence.NewTempo(o.tempo, e.Getenv("OPSBOARD_TEMPO_TOKEN"), nil)
		if err != nil {
			return exitUsage, err
		}
		traces = t
	}
	now := e.Now()
	var known *rules.Known
	if o.known != "" {
		k, err := loadKnown(o.known, now)
		if err != nil {
			return exitFail, err
		}
		known = &k
	}
	// sketch.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 저장소가 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.db); err != nil {
		return exitFail, fmt.Errorf("저장소 파일: %w", err)
	}
	store, err := sketch.Open(ctx, o.db, sketch.DefaultConfig())
	if err != nil {
		return exitFail, err
	}
	report, err := evaluate(ctx, store, rule, o.date, export.LastClosed(now, export.DefaultGrace))
	if err = errors.Join(err, store.Close()); err != nil {
		if errors.Is(err, rules.ErrBadDate) || errors.Is(err, rules.ErrNotBusinessDay) ||
			errors.Is(err, rules.ErrDayOpen) || errors.Is(err, sketch.ErrBadRange) {
			return exitUsage, err
		}
		return exitFail, err
	}

	records, err := applyState(ctx, o.stateDB, rule, report, known, now)
	if err != nil {
		if errors.Is(err, candidate.ErrStaleDate) {
			return exitUsage, err
		}
		return exitFail, err
	}
	out := buildOutput(rule, report, records, known, now)
	if err := attachEvidence(ctx, traces, rule, out.Candidates, e.Stderr); err != nil {
		return exitFail, err
	}
	if err := emit(o.out, out, e.Stdout); err != nil {
		return exitFail, err
	}
	if !report.Collected {
		return exitUndecidable, nil
	}
	return exitOK, nil
}

func evaluate(ctx context.Context, r rules.Reader, rule rules.Slow, date string, closed time.Time) (rules.Report, error) {
	if date == "latest" {
		var err error
		if date, err = rules.LatestDay(rule, closed); err != nil {
			return rules.Report{}, err
		}
	}
	return rules.EvaluateSlow(ctx, r, rule, date, closed)
}

// applyState는 판정을 상태 저장소에 반영한다. 판정 불가면 상태를 바꾸지 않는다.
func applyState(ctx context.Context, path string, rule rules.Slow, report rules.Report, known *rules.Known, now time.Time) (records []candidate.Record, err error) {
	store, err := candidate.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	if !report.Collected {
		return nil, nil
	}
	return store.Apply(ctx, candidate.Evaluation{RuleID: rule.ID, RuleVersion: rule.Version, Report: report, Known: known}, now)
}

// attachEvidence는 출력 순서로 max_candidates개까지 근거를 붙인다. src가 nil이면 조회하지 않는다.
// 조회 실패는 경고로 남기고 후보를 그대로 낸다. 전체 시간 제한을 넘긴 것만 오류다.
func attachEvidence(ctx context.Context, src evidence.Source, rule rules.Slow, list []outputEndpoint, stderr io.Writer) error {
	for i := range list {
		c := &list[i]
		switch {
		case src == nil:
			c.Evidence.Status = evidence.StatusNotRequested
			continue
		case i >= rule.Evidence.MaxCandidates:
			c.Evidence.Status = evidence.StatusSkipped
			continue
		}
		req, err := evidenceRequest(rule, *c)
		if err != nil {
			return err
		}
		c.Evidence = evidence.Collect(ctx, src, req)
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("근거 조회 중단: %w", err)
		}
		if c.Evidence.Status == evidence.StatusUnavailable {
			_, _ = fmt.Fprintf(stderr, "경고: %s의 근거를 붙이지 못함: %s\n", c.ID, c.Evidence.Reason)
		}
	}
	return nil
}

// evidenceRequest는 느린 날의 업무 시간대를 찾을 범위로, levels_ms[0](느린 날의 기준)을 최소 지연으로 쓴다.
func evidenceRequest(rule rules.Slow, c outputEndpoint) (evidence.Request, error) {
	req := evidence.Request{
		Key:                sketch.Key{Service: c.Service, Method: c.Method, Route: c.Route},
		MinDuration:        milliseconds(rule.LevelsMS[0]),
		SampleTraces:       rule.Evidence.SampleTraces,
		TopSpans:           rule.Evidence.TopSpans,
		SequentialMinCalls: rule.Evidence.SequentialMinCalls,
	}
	for _, d := range c.Days {
		if d.State != rules.DaySlow {
			continue
		}
		from, to, err := rule.BusinessRange(d.Date)
		if err != nil {
			return evidence.Request{}, err
		}
		req.Days = append(req.Days, evidence.SlowDay{Date: d.Date, From: from, To: to, P50: milliseconds(d.P50MS)})
	}
	return req, nil
}

func milliseconds(ms float64) time.Duration { return time.Duration(ms * float64(time.Millisecond)) }

// emit은 v를 JSON 하나로 낸다. HTML 이스케이프를 끈다.
func emit(path string, v any, stdout io.Writer) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("결과 만들기: %w", err)
	}
	return write(path, buf.Bytes(), stdout)
}

func loadRule(path string) (rules.Slow, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Slow{}, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadSlow(f)
}

func loadKnown(path string, now time.Time) (rules.Known, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Known{}, fmt.Errorf("known 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadKnown(f, now)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func stamps(times []time.Time) []string {
	out := []string{}
	for _, t := range times {
		out = append(out, stamp(t))
	}
	return out
}

// buildOutput은 known이 nil이면 확인하지 않은 것으로 낸다. 판정 불가면 candidates를 비운다.
// records는 Apply가 돌려준 것이라 규칙을 만족한 엔드포인트를 모두 담는다.
func buildOutput(rule rules.Slow, r rules.Report, records []candidate.Record, known *rules.Known, now time.Time) candidatesOutput {
	byKey := map[sketch.Key]candidate.Record{}
	for _, rec := range records {
		byKey[rec.Key] = rec
	}
	out := candidatesOutput{
		Schema: candidatesSchema, Date: r.Date, AsOf: stamp(now),
		Rule: outputRule{ID: rule.ID, Version: rule.Version, LevelsMS: rule.LevelsMS,
			LookbackDays: rule.LookbackDays, MinSlowDays: rule.MinSlowDays},
		Collected: r.Collected, EmptyHours: stamps(r.EmptyHours), KeyLimitHours: stamps(r.KeyLimitHours),
		Candidates: []outputEndpoint{}, Excluded: []outputExcluded{}, Stopped: []outputStopped{},
	}
	if known != nil {
		out.KnownIssues = outputKnown{Checked: true, AsOf: stamp(known.AsOf)}
	}
	for _, v := range r.Endpoints {
		if v.Verdict == rules.Undecided {
			out.Undecided++
		}
		if v.Verdict != rules.Satisfied || !r.Collected {
			continue
		}
		id := rules.EndpointID(v.Key)
		rec := byKey[v.Key]
		if rec.State != candidate.StateOpen {
			x := outputExcluded{ID: id, Reason: string(rec.State)}
			if rec.State == candidate.StateIssued {
				x.Ref = rec.IssueRef
			}
			out.Excluded = append(out.Excluded, x)
			continue
		}
		out.Candidates = append(out.Candidates, outputEndpoint{
			ID: id, Service: v.Service, Method: v.Method, Route: v.Route,
			LevelMS: v.LevelMS, SlowDays: v.SlowDays, UnknownDays: v.UnknownDays, SlowHours: v.SlowHours, Days: v.Days,
			Fingerprint: rec.Fingerprint, State: string(rec.State), New: rec.FirstSeenOn == r.Date,
			Returned: rec.ReturnedOn == r.Date, ReturnCount: rec.ReturnCount,
		})
	}
	slices.SortFunc(out.Candidates, func(a, b outputEndpoint) int {
		return cmp.Or(cmp.Compare(b.LevelMS, a.LevelMS), cmp.Compare(b.SlowDays, a.SlowDays), cmp.Compare(a.ID, b.ID))
	})
	for _, s := range r.Stopped {
		out.Stopped = append(out.Stopped, outputStopped{
			ID: rules.EndpointID(s.Key), LastRequestHour: stamp(s.LastRequestHour), ActiveDays: s.ActiveDays,
		})
	}
	return out
}

// write는 path가 비면 stdout에 쓰고, 아니면 같은 디렉터리의 임시 파일에 쓴 뒤 이름을 바꾼다.
func write(path string, data []byte, stdout io.Writer) (err error) {
	if path == "" {
		if _, err := stdout.Write(data); err != nil {
			return fmt.Errorf("결과 쓰기: %w", err)
		}
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("임시 파일: %w", err)
	}
	defer func() {
		if err != nil {
			// Close를 이미 했으면 두 번째 Close 오류는 버린다. 원래 오류가 먼저다.
			_ = tmp.Close()
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("결과 쓰기: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("결과 fsync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("결과 닫기: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("결과 이름 바꾸기: %w", err)
	}
	return nil
}
