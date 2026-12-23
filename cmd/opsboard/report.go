package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/export"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
	"github.com/bot-loop/ops-board/score"
	"github.com/bot-loop/ops-board/sketch"
	"github.com/bot-loop/ops-board/weekly"
)

type reportOptions struct {
	week, db, stateDB, alertsDB, issues, rules, slowRules, scoresOut, out string
	timeout                                                               time.Duration
}

// reportPlan은 실행 전에 인자와 규칙 파일에서 정한 것이다.
type reportPlan struct {
	rule     rules.Weekly
	slow     rules.Slow
	from, to time.Time
	now      time.Time
}

func report(ctx context.Context, args []string, e env) int {
	var o reportOptions
	var rec recordFlags
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.week, "week", "", "닫힌 ISO 주. 예: 2026-W51")
	fs.StringVar(&o.db, "db", "", "sketch 저장소 파일")
	fs.StringVar(&o.stateDB, "state-db", "", "후보 상태 저장소 파일")
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일")
	fs.StringVar(&o.issues, "issues", "", "ops-board.issues.v1 파일")
	fs.StringVar(&o.rules, "rules", "", "보고 규칙 파일")
	fs.StringVar(&o.slowRules, "slow-rules", "", "업무 시간대를 읽을 늘 느린 곳 규칙 파일")
	fs.StringVar(&o.scoresOut, "scores-out", "out/scores.jsonl", "Score를 붙일 파일")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.week == "" || o.db == "" || o.stateDB == "" || o.alertsDB == "" || o.issues == "" ||
		o.rules == "" || o.slowRules == "" || o.scoresOut == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	p, err := prepareReport(o, e.Now())
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("report")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run.TaskKey, run.RuleID, run.RuleVersion = "report:"+o.week, p.rule.ID, p.rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		res, err := runReport(ctx, o, p, e.Stderr)
		if err != nil {
			return outcome{code: exitFail}, err
		}
		return res, nil
	})
}

// prepareReport의 오류는 모두 인자나 규칙 파일의 오류다.
func prepareReport(o reportOptions, now time.Time) (p reportPlan, err error) {
	f, err := os.Open(o.rules)
	if err != nil {
		return p, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	if p.rule, err = rules.LoadWeekly(f); err != nil {
		return p, err
	}
	if p.slow, err = loadRule(o.slowRules); err != nil {
		return p, err
	}
	if err = p.slow.CheckWholeHourZone(); err != nil {
		return p, err
	}
	p.now = now
	p.from, p.to, err = p.rule.Week(o.week, export.LastClosed(now, export.DefaultGrace))
	return p, err
}

// runReport는 저장소를 읽어 보고를 만들고 처음 계산한 기준값을 저장한다. Score는 결과를 쓴 뒤에 붙인다.
func runReport(ctx context.Context, o reportOptions, p reportPlan, stderr io.Writer) (res outcome, err error) {
	issues, err := loadIssues(o.issues)
	if err != nil {
		return res, err
	}
	in := weekly.Input{Week: o.week, From: p.from, To: p.to, Rule: p.rule, Slow: p.slow, Issues: issues,
		Closed: export.LastClosed(p.now, export.DefaultGrace), RetainedAfter: p.now.Add(-sketch.DefaultConfig().Retention)}

	// 읽기 전용으로 여는 저장소는 없는 파일을 만들지 않는다.
	sketches, err := sketch.OpenReadOnly(ctx, o.db, sketch.DefaultConfig())
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, sketches.Close()) }()
	if in.EmptyBusinessHours, err = emptyHours(ctx, sketches, p); err != nil {
		return res, err
	}
	if in.EmptyBusinessHours > 0 {
		_, _ = fmt.Fprintf(stderr, "경고: %s의 업무 시간 %d개에 받은 span이 없음\n", o.week, in.EmptyBusinessHours)
	}
	alerts, err := alert.OpenReadOnly(ctx, o.alertsDB)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, alerts.Close()) }()
	if in.Alerts, err = alerts.PeriodStats(ctx, p.from, p.to); err != nil {
		return res, err
	}

	// candidate.Open은 없는 파일을 만들므로, 잘못 준 경로가 후보 없음이 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.stateDB); err != nil {
		return res, fmt.Errorf("후보 저장소 파일: %w", err)
	}
	state, err := candidate.Open(ctx, o.stateDB)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, state.Close()) }()
	if in.Candidates, err = state.List(ctx); err != nil {
		return res, err
	}
	if in.Baselines, err = state.Baselines(ctx); err != nil {
		return res, err
	}
	if in.Returned, err = state.Returned(ctx, p.from.Format(time.DateOnly), p.to.AddDate(0, 0, -1).Format(time.DateOnly)); err != nil {
		return res, err
	}

	built, err := weekly.Build(ctx, sketches, in)
	if err != nil {
		return res, err
	}
	if err := state.SaveBaselines(ctx, built.Baselines); err != nil {
		return res, err
	}
	out := built.Output
	if res.body, err = encode(out); err != nil {
		return res, err
	}
	res.code = exitOK
	res.counts = map[string]int64{
		"new": int64(out.Candidates.New), "returned": int64(out.Candidates.Returned),
		"converted": int64(out.Conversion.Converted), "deltas": int64(len(out.Improvements)),
		"pending": int64(len(out.Pending)), "notices": int64(out.Alerts.Page + out.Alerts.Ticket),
		"scores": int64(len(built.Scores)),
	}
	if len(built.Scores) > 0 {
		res.after = func(context.Context) error { return score.Append(o.scoresOut, built.Scores...) }
	}
	return res, nil
}

func loadIssues(path string) (rules.Issues, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Issues{}, fmt.Errorf("issues 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadIssues(f)
}

// emptyHours는 보고 주의 업무 시간 가운데 받은 span이 0인 창의 수다.
func emptyHours(ctx context.Context, store *sketch.Store, p reportPlan) (n int, err error) {
	ranges, err := p.slow.BusinessRanges(p.from, p.to)
	if err != nil {
		return 0, err
	}
	snap, err := store.Snapshot(ctx, p.from.UTC(), p.to.UTC())
	if err != nil {
		return 0, err
	}
	received := map[int64]int64{}
	for _, s := range snap.Stats {
		received[s.Start.Unix()] = s.Received
	}
	for _, r := range ranges {
		for t := r.From; t.Before(r.To); t = t.Add(time.Hour) {
			if received[t.Unix()] == 0 {
				n++
			}
		}
	}
	return n, nil
}
