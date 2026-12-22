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
	"github.com/bot-loop/ops-board/blockreport"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
)

const blockReportSchema = "ops-board.block_report.v1"

type blockReportOptions struct {
	week, records, alertsDB, rules, out string
	timeout                             time.Duration
}

type blockReportOutput struct {
	Schema string `json:"schema"`
	Week   string `json:"week"`
	Rule   struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	} `json:"rule"`
	blockreport.Report
}

type blockReportPlan struct {
	rule          rules.BlockReport
	from, to, now time.Time
}

func blockReport(ctx context.Context, args []string, e env) int {
	var o blockReportOptions
	var rec recordFlags
	fs := flag.NewFlagSet("block-report", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.week, "week", "", "보고할 ISO 주(2006-W01)")
	fs.StringVar(&o.records, "records", "", "ops-board.block_records.v1 파일")
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일")
	fs.StringVar(&o.rules, "rules", "", "규칙 파일")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.week == "" || o.records == "" || o.alertsDB == "" || o.rules == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	p, err := prepareBlockReport(o, e.Now())
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("block-report")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run.TaskKey, run.RuleID, run.RuleVersion = "block-report:"+o.week, p.rule.ID, p.rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		res, err := runBlockReport(ctx, o, p, e.Stderr)
		if err != nil {
			return outcome{code: exitFail}, err
		}
		return res, nil
	})
}

// prepareBlockReport의 오류는 모두 인자나 규칙 파일의 오류다.
func prepareBlockReport(o blockReportOptions, now time.Time) (p blockReportPlan, err error) {
	f, err := os.Open(o.rules)
	if err != nil {
		return p, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	if p.rule, err = rules.LoadBlockReport(f); err != nil {
		return p, err
	}
	p.now = now
	p.from, p.to, err = p.rule.Week(o.week, now)
	return p, err
}

func runBlockReport(ctx context.Context, o blockReportOptions, p blockReportPlan, stderr io.Writer) (res outcome, err error) {
	records, err := loadBlockRecords(o.records)
	if err != nil {
		return res, err
	}
	// alert.Open은 없는 파일을 만들므로, 잘못 준 경로가 제안 0건이 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.alertsDB); err != nil {
		return res, fmt.Errorf("알림 저장소 파일: %w", err)
	}
	store, err := alert.Open(ctx, o.alertsDB)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	proposed, err := store.BlockProposals(ctx, p.from, p.to)
	if err != nil {
		return res, err
	}
	out := blockReportOutput{Schema: blockReportSchema, Week: o.week}
	out.Rule.ID, out.Rule.Version = p.rule.ID, p.rule.Version
	out.Report, err = blockreport.Build(blockreport.Input{From: p.from, To: p.to, Now: p.now,
		ExpiryGrace: p.rule.ExpiryGrace, Proposed: proposed, Records: records})
	if err != nil {
		return res, err
	}
	missing, failed, unknown := len(out.MissingInRecords), out.Execution.ReadbackFailed, out.Execution.ReadbackUnknown
	if missing+failed+unknown+len(out.Overdue) > 0 {
		_, _ = fmt.Fprintf(stderr, "경고: 기록에 없는 제안 %d, 적용 확인 실패 %d, 확인하지 않은 적용 %d, 만료 지난 규칙 %d\n",
			missing, failed, unknown, len(out.Overdue))
	}
	if res.body, err = encode(out); err != nil {
		return res, err
	}
	res.code = exitOK
	res.counts = map[string]int64{
		"proposed": int64(out.Proposed), "missing": int64(missing),
		"approved": int64(out.Approval.Approved), "unapproved": int64(out.Approval.Unapproved),
		"apply_failed": int64(out.Execution.ApplyFailed), "readback_failed": int64(failed),
		"readback_unknown": int64(unknown), "wrong_blocks": int64(out.WrongBlocks), "overdue": int64(len(out.Overdue)),
	}
	return res, nil
}

func loadBlockRecords(path string) (blockreport.Records, error) {
	f, err := os.Open(path)
	if err != nil {
		return blockreport.Records{}, fmt.Errorf("records 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return blockreport.Load(f)
}
