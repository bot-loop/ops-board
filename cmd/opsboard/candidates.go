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
	"github.com/bot-loop/ops-board/internal/backend"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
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
	var rec recordFlags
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
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.db == "" || o.rules == "" || o.date == "" || o.stateDB == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	p, err := prepareCandidates(o, e)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("candidates")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run.TaskKey, run.RuleID, run.RuleVersion = "slow-candidates:"+p.date, p.rule.ID, p.rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		return judgeCandidates(ctx, o, p, e)
	})
}

// candidatesPlan은 실행 전에 인자와 규칙 파일에서 정한 것이다.
type candidatesPlan struct {
	rule   rules.Slow
	traces evidence.Source
	now    time.Time
	date   string // latest를 푼 현지 날짜
}

// prepareCandidates의 오류는 모두 인자나 규칙 파일의 오류다.
func prepareCandidates(o candidatesOptions, e env) (p candidatesPlan, err error) {
	if p.rule, err = loadRule(o.rules); err != nil {
		return p, err
	}
	if o.tempo != "" {
		t, err := evidence.NewTempo(o.tempo, e.Getenv("OPSBOARD_TEMPO_TOKEN"), nil)
		if err != nil {
			return p, err
		}
		p.traces = t
	}
	p.now, p.date = e.Now(), o.date
	if o.date == "latest" {
		p.date, err = rules.LatestDay(p.rule, export.LastClosed(p.now, export.DefaultGrace))
		return p, err
	}
	if _, err := time.Parse(time.DateOnly, o.date); err != nil {
		return p, fmt.Errorf("%w: %q", rules.ErrBadDate, o.date)
	}
	return p, nil
}

// judgeCandidates는 판정하고 상태를 반영해 결과를 만든다. 결과는 쓰지 않는다.
func judgeCandidates(ctx context.Context, o candidatesOptions, p candidatesPlan, e env) (outcome, error) {
	fail := func(code int, err error) (outcome, error) { return outcome{code: code}, err }
	var known *rules.Known
	if o.known != "" {
		k, err := loadKnown(o.known, p.now)
		if err != nil {
			return fail(exitFail, err)
		}
		known = &k
	}
	// sketch.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 저장소가 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.db); err != nil {
		return fail(exitFail, fmt.Errorf("저장소 파일: %w", err))
	}
	store, err := sketch.Open(ctx, o.db, sketch.DefaultConfig())
	if err != nil {
		return fail(exitFail, err)
	}
	report, err := rules.EvaluateSlow(ctx, store, p.rule, p.date, export.LastClosed(p.now, export.DefaultGrace))
	if err = errors.Join(err, store.Close()); err != nil {
		if errors.Is(err, rules.ErrBadDate) || errors.Is(err, rules.ErrNotBusinessDay) ||
			errors.Is(err, rules.ErrDayOpen) || errors.Is(err, sketch.ErrBadRange) {
			return fail(exitUsage, err)
		}
		return fail(exitFail, err)
	}

	records, err := applyState(ctx, o.stateDB, p.rule, report, known, p.now)
	if err != nil {
		if errors.Is(err, candidate.ErrStaleDate) {
			return fail(exitUsage, err)
		}
		return fail(exitFail, err)
	}
	out := buildOutput(p.rule, report, records, known, p.now)
	if err := attachEvidence(ctx, p.traces, p.rule, out.Candidates, e.Stderr); err != nil {
		return fail(exitFail, err)
	}
	body, err := encode(out)
	if err != nil {
		return fail(exitFail, err)
	}
	res := outcome{code: exitOK, body: body, timedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}
	res.counts, res.fingerprints = summarizeCandidates(out)
	if !report.Collected {
		res.code = exitUndecidable
	}
	return res, nil
}

// summarizeCandidates는 실행 기록에 남길 수와 지문이다. 서비스와 라우트 이름은 넣지 않는다.
func summarizeCandidates(out candidatesOutput) (map[string]int64, []string) {
	counts := map[string]int64{
		"candidates": int64(len(out.Candidates)), "new": 0, "returned": 0, "suppressed": 0, "issued": 0, "resolved": 0,
		"undecided": int64(out.Undecided), "stopped": int64(len(out.Stopped)), "evidence_missing": 0,
	}
	var fingerprints []string
	for _, c := range out.Candidates {
		if c.New {
			counts["new"]++
		}
		if c.Returned {
			counts["returned"]++
		}
		if c.New || c.Returned {
			fingerprints = append(fingerprints, c.Fingerprint)
		}
		if c.Evidence.Status != evidence.StatusOK {
			counts["evidence_missing"]++
		}
	}
	for _, x := range out.Excluded {
		counts[x.Reason]++ // suppressed, issued, resolved
	}
	return counts, fingerprints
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

// Tempo 조회가 이만큼의 후보(cache-cost는 접두사)에서 연달아 실패하면 남은 것은 조회하지 않는다.
const maxEvidenceFailures = 3

// 연속 실패 때문에 조회하지 않은 후보와 접두사의 reason이다.
const reasonAborted = "aborted"

// attachEvidence는 출력 순서로 max_candidates개까지 근거를 붙인다. src가 nil이면 조회하지 않는다.
// 조회 실패, 연속 실패에 따른 중단, 전체 시간 제한은 unavailable과 경고로 남기고 후보를 그대로 낸다.
// 상태 저장소는 이미 갱신한 뒤라, 조회 때문에 결과를 버리면 저장한 후보가 결과에 없게 된다.
func attachEvidence(ctx context.Context, src evidence.Source, rule rules.Slow, list []outputEndpoint, stderr io.Writer) error {
	failures := 0
	for i := range list {
		c := &list[i]
		switch {
		case src == nil:
			c.Evidence.Status = evidence.StatusNotRequested
			continue
		case i >= rule.Evidence.MaxCandidates:
			c.Evidence.Status = evidence.StatusSkipped
			continue
		case ctx.Err() != nil:
			c.Evidence = evidence.Evidence{Status: evidence.StatusUnavailable, Reason: backend.ReasonTimeout}
		case failures >= maxEvidenceFailures:
			c.Evidence = evidence.Evidence{Status: evidence.StatusUnavailable, Reason: reasonAborted}
		default:
			req, err := evidenceRequest(rule, *c)
			if err != nil {
				return err
			}
			c.Evidence = evidence.Collect(ctx, src, req)
		}
		if c.Evidence.Status != evidence.StatusUnavailable {
			failures = 0
			continue
		}
		failures++
		_, _ = fmt.Fprintf(stderr, "경고: %s의 근거를 붙이지 못함: %s\n", c.ID, c.Evidence.Reason)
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

// --out 결과 파일의 권한이다.
const (
	// 봇 실행의 결과는 받는 쪽 계정이 파일 그룹으로 읽는다.
	resultFileMode os.FileMode = 0o640
	// vote와 state의 결과에는 사람 id가 들어갈 수 있어 만든 계정만 읽는다.
	personFileMode os.FileMode = 0o600
)

// emit은 v를 JSON 하나로 낸다.
func emit(path string, v any, stdout io.Writer) error {
	data, err := encode(v)
	if err != nil {
		return err
	}
	return write(path, data, personFileMode, stdout)
}

// encode는 v를 JSON 한 줄로 만든다. HTML 이스케이프를 끈다.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("결과 만들기: %w", err)
	}
	return buf.Bytes(), nil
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

// write는 path가 비면 stdout에 쓰고, 아니면 같은 디렉터리의 임시 파일에 쓰고 권한을 mode로 맞춘 뒤 이름을 바꾼다.
func write(path string, data []byte, mode os.FileMode, stdout io.Writer) (err error) {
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
	// CreateTemp의 권한은 0600이라 이름을 바꾸기 전에 직접 정한다.
	if err := tmp.Chmod(mode); err != nil {
		return fmt.Errorf("결과 권한: %w", err)
	}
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
