package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/bot-loop/bot-record/reconcile"
	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
	"github.com/bot-loop/ops-board/sketch"
)

// collectSubject는 수집 멈춤 알림의 대상이다. 저장소 하나에 대상이 하나다.
const collectSubject = "collect"

type collectCheckOptions struct {
	db, rules, alertsDB, out string
	timeout                  time.Duration
}

// collectCheckOutput의 앞 네 키는 reconcile-daily -json과 같은 이름과 타입이다.
type collectCheckOutput struct {
	Day      string              `json:"day"`
	OK       bool                `json:"ok"`
	Problems []reconcile.Problem `json:"problems"`
	Errors   []string            `json:"errors"`
	Notices  []alert.Notice      `json:"notices"`
}

func collectCheck(ctx context.Context, args []string, e env) int {
	var o collectCheckOptions
	var rec recordFlags
	fs := flag.NewFlagSet("collect-check", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.db, "db", "", "sketch 저장소 파일")
	fs.StringVar(&o.rules, "rules", "", "규칙 파일")
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일. 없으면 만든다")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.db == "" || o.rules == "" || o.alertsDB == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	rule, err := loadCollectRule(o.rules)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("collect-check")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	now := e.Now()
	run.TaskKey, run.RuleID, run.RuleVersion = "collect-check:"+stamp(now.Truncate(time.Hour)), rule.ID, rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		res, err := runCollectCheck(ctx, o, rule, now)
		if err != nil {
			return outcome{code: exitFail}, err
		}
		return res, nil
	})
}

func loadCollectRule(path string) (rules.Collect, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Collect{}, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadCollect(f)
}

// runCollectCheck는 판정을 알림 저장소에 반영해 결과를 만든다. 내보낸 표시는 결과를 쓴 뒤에 한다.
func runCollectCheck(ctx context.Context, o collectCheckOptions, rule rules.Collect, now time.Time) (res outcome, err error) {
	fresh, err := readFreshness(ctx, o.db, rule, now)
	if err != nil {
		return res, err
	}
	out := collectCheckOutput{
		Day: now.UTC().Format(time.DateOnly), OK: fresh.Code == "",
		Problems: []reconcile.Problem{}, Errors: []string{}, Notices: []alert.Notice{},
	}
	signal := alert.Signal{RuleID: rule.ID, RuleVersion: rule.Version, Subject: collectSubject, State: alert.OK}
	if !out.OK {
		signal.State, signal.Severity, signal.Code = alert.Firing, alert.Severity(rule.Severity), fresh.Code
		out.Problems = append(out.Problems, reconcile.Problem{Bot: rule.Bot, Kind: reconcile.Silent,
			Calls: fresh.Runs, Traces: int(fresh.Received), Detail: freshnessDetail(rule, fresh)})
	}

	alerts, err := alert.Open(ctx, o.alertsDB)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, alerts.Close()) }()
	if err := alerts.Observe(ctx, []alert.Signal{signal}, now); err != nil {
		return res, err
	}
	due, err := alerts.Due(ctx, rule.ID)
	if err != nil {
		return res, err
	}
	out.Notices = append(out.Notices, due...)
	body, err := encode(out)
	if err != nil {
		return res, err
	}
	res = outcome{code: exitOK, body: body, counts: map[string]int64{
		"problems": int64(len(out.Problems)), "runs": int64(fresh.Runs), "received": fresh.Received, "notices": int64(len(due)),
	}}
	if !out.OK {
		res.code = exitProblem
	}
	if len(due) > 0 {
		res.after = func(ctx context.Context) error { return markNotified(ctx, o.alertsDB, due, now) }
	}
	return res, nil
}

func readFreshness(ctx context.Context, path string, rule rules.Collect, now time.Time) (fresh rules.Freshness, err error) {
	// sketch.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 저장소가 되지 않게 먼저 확인한다.
	if _, err := os.Stat(path); err != nil {
		return fresh, fmt.Errorf("저장소 파일: %w", err)
	}
	store, err := sketch.Open(ctx, path, sketch.DefaultConfig())
	if err != nil {
		return fresh, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	return rules.CheckCollect(ctx, store, rule, now)
}

// freshnessDetail은 원인 코드로 시작한다.
func freshnessDetail(rule rules.Collect, f rules.Freshness) string {
	switch {
	case f.Code == rules.CodeNoSpans:
		return fmt.Sprintf("%s: 닫힌 창 %d개에 받은 span이 없음", f.Code, rule.QuietHours)
	case f.LastRun.IsZero():
		return f.Code + ": 성공한 collect가 없음"
	}
	return fmt.Sprintf("%s: 마지막 성공 %s가 %s보다 오래됨", f.Code, stamp(f.LastRun), rule.MaxRunAge)
}

func markNotified(ctx context.Context, path string, due []alert.Notice, now time.Time) (err error) {
	alerts, err := alert.Open(ctx, path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, alerts.Close()) }()
	ids := make([]string, len(due))
	for i, n := range due {
		ids[i] = n.ID
	}
	return alerts.MarkNotified(ctx, ids, now)
}
