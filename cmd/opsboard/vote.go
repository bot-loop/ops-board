package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/score"
)

const voteOutputSchema = "ops-board.vote.v1"

// person은 불투명한 사람 id다. 이메일과 표시 이름은 받지 않는다.
var person = regexp.MustCompile(`^person:[a-z0-9][a-z0-9_-]{0,63}$`)

type voteOptions struct {
	alertsDB, fingerprint, by, value, scoresOut, out string
	occurrence                                       int
	timeout                                          time.Duration
}

type voteOutput struct {
	Schema string      `json:"schema"`
	Score  score.Score `json:"score"`
}

func vote(ctx context.Context, args []string, e env) int {
	var o voteOptions
	fs := flag.NewFlagSet("vote", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일")
	fs.StringVar(&o.fingerprint, "fingerprint", "", "알림 지문")
	fs.IntVar(&o.occurrence, "occurrence", 0, "발생 번호")
	fs.StringVar(&o.by, "by", "", "person:<id>")
	fs.StringVar(&o.value, "value", "", "needed(봐야 했음) 또는 not_needed(안 봐도 됐음)")
	fs.StringVar(&o.scoresOut, "scores-out", "out/scores.jsonl", "Score를 붙일 파일")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.alertsDB == "" || o.fingerprint == "" || o.occurrence < 1 || !person.MatchString(o.by) ||
		(o.value != alert.VoteNeeded && o.value != alert.VoteNotNeeded) || o.scoresOut == "" || o.timeout <= 0 {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	occurrence, err := saveVote(ctx, o, e.Now())
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		if errors.Is(err, alert.ErrNoOccurrence) {
			return exitUsage
		}
		return exitFail
	}
	s := reaction(occurrence, o.by, o.value)
	// 표는 저장소에 남았다. 다시 실행하면 같은 id의 Score가 붙는다.
	if err := score.Append(o.scoresOut, s); err != nil {
		_, _ = fmt.Fprintf(e.Stderr, "Score 저장: %v\n", err)
		return exitRecord
	}
	if err := emit(o.out, voteOutput{Schema: voteOutputSchema, Score: s}, e.Stdout); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitRecord
	}
	return exitOK
}

// reaction의 At은 누른 시각이 아니라 발생 시각이다. 저장소는 id, 이름, 날짜가 같아야 앞의 Score를 덮는다.
func reaction(o alert.Occurrence, by, value string) score.Score {
	const name = "helpful_reaction"
	subject := fmt.Sprintf("alert:%s/%d", o.Fingerprint, o.Number)
	s := score.Score{ID: score.ID(name, subject, by), Name: name, DataType: "BOOLEAN", Subject: subject, By: by,
		At: stamp(o.FiredAt)}
	if value == alert.VoteNeeded {
		s.Value = 1
	}
	return s
}

func saveVote(ctx context.Context, o voteOptions, now time.Time) (occurrence alert.Occurrence, err error) {
	// alert.Open은 없는 파일을 만들므로, 잘못 준 경로를 먼저 거른다.
	if _, err := os.Stat(o.alertsDB); err != nil {
		return occurrence, fmt.Errorf("알림 저장소 파일: %w", err)
	}
	store, err := alert.Open(ctx, o.alertsDB)
	if err != nil {
		return occurrence, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	return store.Vote(ctx, alert.Vote{Fingerprint: o.fingerprint, Number: o.occurrence, Person: o.by, Value: o.value}, now)
}
