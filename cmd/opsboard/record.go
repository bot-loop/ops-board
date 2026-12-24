package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"

	"github.com/bot-loop/bot-record/record"
	"github.com/bot-loop/ops-board/proposal"
	"github.com/bot-loop/ops-board/runrecord"
)

// recordFlags는 실행 기록을 남기는 명령의 공통 인자다.
type recordFlags struct{ botVersion, trigger, dataScope, spansOut string }

func (f *recordFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.botVersion, "bot-version", "", "실행 기록의 bot.version")
	fs.StringVar(&f.trigger, "trigger", "", "human, schedule, interject, bot")
	fs.StringVar(&f.dataScope, "data-scope", "", "internal 또는 customer")
	fs.StringVar(&f.spansOut, "spans-out", "out/spans.jsonl", "실행 기록을 붙일 파일")
}

func (f recordFlags) missing() bool {
	return f.botVersion == "" || f.trigger == "" || f.dataScope == "" || f.spansOut == ""
}

func (f recordFlags) run(command string) runrecord.Run {
	return runrecord.Run{BotVersion: f.botVersion, Trigger: f.trigger, DataScope: f.dataScope, Command: command}
}

// outcome은 실행한 명령이 돌려주는 것이다. 오류가 함께 오면 code만 쓴다.
type outcome struct {
	code         int
	body         []byte // 결과 JSON
	counts       map[string]int64
	fingerprints []string
	proposed     *record.ProposedAction
	// prepare는 낼 제안 문서를 임시 파일로 쓴다. 기록한 뒤에 Commit한다. nil이면 없음
	prepare  func(context.Context) (proposal.Pending, error)
	after    func(context.Context) error // 결과를 쓰고 기록하고 제안을 낸 뒤 실행. nil이면 없음
	timedOut bool                        // 시간 상한에 닿았지만 결과는 냄
}

// recorded는 job을 실행해 결과를 쓰고, 쓰기까지의 성패를 실행 기록에 남긴다. job이나 결과 쓰기가 실패해도 기록은 남긴다.
// 기록 파일은 결과보다 먼저 연다. 검증에 걸리거나 열지 못하면 결과를 내지 않는다.
// 제안 문서는 기록 전에 임시 파일까지 써서 제출 실패를 기록에 반영하고, 기록을 남긴 뒤에만 낸다.
// after는 그 뒤에만 부른다.
func recorded(ctx context.Context, e env, r runrecord.Run, spansOut, out string, job func(context.Context) (outcome, error)) int {
	start := e.Now()
	res, err := job(ctx)
	r.Status = executionStatus(res.code, err, ctx.Err())
	if err == nil && res.timedOut {
		r.Status = "timeout"
	}
	r.Latency = e.Now().Sub(start)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
	} else {
		r.OutputRef = fmt.Sprintf("sha256:%x", sha256.Sum256(res.body))
		r.Counts, r.Fingerprints, r.Proposed = res.counts, res.fingerprints, res.proposed
	}
	recordFailed := func(err error) int {
		_, _ = fmt.Fprintf(e.Stderr, "실행 기록: %v\n", err)
		return exitRecord
	}

	span, spanErr := runrecord.Span(r)
	if spanErr != nil {
		return recordFailed(spanErr)
	}
	spanFile, spanErr := runrecord.Open(spansOut)
	if spanErr != nil {
		return recordFailed(spanErr)
	}
	var pending proposal.Pending
	var outErr error // 결과 쓰기나 제안 준비의 오류
	if err == nil {
		if outErr = write(out, res.body, resultFileMode, e.Stdout); outErr != nil {
			r.Status, r.OutputRef = "failure", ""
		} else if res.prepare != nil {
			if pending, outErr = res.prepare(ctx); outErr != nil {
				r.Status = executionStatus(exitFail, outErr, ctx.Err())
			}
		}
	}
	if outErr != nil {
		_, _ = fmt.Fprintln(e.Stderr, outErr)
		// 제안을 내지 않으므로 제안은 남기지 않고, 낸 제안 수는 0으로 고친다.
		// 제안이 없는 실행의 proposed(block-report)는 저장소에서 읽은 수라 그대로 둔다.
		if _, ok := r.Counts["proposed"]; ok && r.Proposed != nil {
			r.Counts["proposed"] = 0
		}
		r.Proposed = nil
		span, spanErr = runrecord.Span(r)
	}
	if spanErr == nil {
		spanErr = runrecord.Append(spanFile, span)
	}
	if spanErr = errors.Join(spanErr, spanFile.Close()); spanErr != nil {
		return recordFailed(errors.Join(spanErr, pending.Discard()))
	}
	if err != nil {
		return res.code
	}
	if outErr != nil {
		return exitRecord
	}
	if err := pending.Commit(); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitRecord
	}
	if res.after != nil {
		if err := res.after(ctx); err != nil {
			_, _ = fmt.Fprintln(e.Stderr, err)
			return exitRecord
		}
	}
	return res.code
}

// executionStatus는 종료 코드를 bot.execution_status로 바꾼다.
func executionStatus(code int, err, ctxErr error) string {
	switch {
	case err != nil && errors.Is(ctxErr, context.DeadlineExceeded):
		return "timeout"
	// 오류 없이 exitFail인 것은 결과는 냈고 제안을 거부한 실행이다.
	case err != nil, code == exitProblem, code == exitFail:
		return "failure"
	case code == exitUndecidable:
		return "undecidable"
	}
	return "success"
}
