// Command opsboard는 관측 자료를 누적해 내보내고, 누적한 자료에 규칙을 적용해 결과를 JSON으로 낸다.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	exitOK          = 0 // 끝까지 실행함. 후보가 있어도 0
	exitFail        = 1 // 저장소, 입력 파일, 외부 조회의 실패
	exitUsage       = 2 // 인자나 규칙 파일 오류, 받을 수 없는 날짜·대상
	exitUndecidable = 3 // 수집 자료가 없어 판정 불가. 결과 JSON은 냄
	exitRecord      = 4 // 실행 기록이나 결과를 저장하지 못함
	exitProblem     = 5 // 검사를 끝냈고 문제를 찾음. 결과 JSON은 냄
)

const usage = `사용법:
  opsboard block-report --week <2006-W01> --records <파일> --alerts-db <파일> --rules <파일> [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
  opsboard burn --prometheus <URL> --rules <파일> --alerts-db <파일> [--alertmanager <URL>] [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
    (토큰은 환경 변수 OPSBOARD_PROMETHEUS_TOKEN, OPSBOARD_ALERTMANAGER_TOKEN)
  opsboard candidates --db <파일> --rules <파일> --date <2006-01-02|latest> --state-db <파일> [--known <파일>] [--tempo <URL>] [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
    (Tempo 토큰은 환경 변수 OPSBOARD_TEMPO_TOKEN)
  opsboard cache-cost --db <파일> --rules <파일> --owners <파일> --from <RFC3339> --to <RFC3339> [--top 10] [--tempo <URL>] [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
  opsboard card --alerts-db <파일> --fingerprint <지문> --rules <파일> --burn-rules <파일> --prometheus <URL> [--tempo <URL>] [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
  opsboard collect --in <디렉터리> --db <파일> --export-dir <디렉터리> [--window 48h] [--file-mode 0640] [--keep 168h] [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
  opsboard collect-check --db <파일> --rules <파일> --alerts-db <파일> [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
  opsboard log-errors --week <2006-W01> --logs <디렉터리> --rules <파일> --state-db <파일> --alerts-db <파일> [--checkout <서비스>=<경로>]
      [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope internal [--spans-out out/spans.jsonl]
  opsboard propose block --logs <디렉터리> --rules <파일> --alerts-db <파일> --out-dir <디렉터리> [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope internal [--spans-out out/spans.jsonl]
  opsboard propose mute --alerts-db <파일> --rules <파일> --out-dir <디렉터리> [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope internal [--spans-out out/spans.jsonl]
  opsboard propose issue --state-db <파일> --targets <파일> --fingerprint <지문> --by person:<id> --out-dir <디렉터리>
      [--candidates <파일>] [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope internal [--spans-out out/spans.jsonl]
  opsboard report --week <2006-W01> --db <파일> --state-db <파일> --alerts-db <파일> --issues <파일> --rules <파일> --slow-rules <파일>
      [--scores-out out/scores.jsonl] [--out <파일>] [--timeout 10m]
      --bot-version <값> --trigger <human|schedule|interject|bot> --data-scope <internal|customer> [--spans-out out/spans.jsonl]
  opsboard serve --addr 127.0.0.1:<포트> --db <파일> --state-db <파일> --collect-rules <파일> [--alerts-db <파일>]
      [--candidates <파일>] [--proposal-base <URL>]
  opsboard vote --alerts-db <파일> --fingerprint <지문> --occurrence <번호> --by person:<id> --value <needed|not_needed>
      [--scores-out out/scores.jsonl] [--out <파일>] [--timeout 10m]
  opsboard state list --state-db <파일> [--state open|suppressed|issued|resolved]
  opsboard state suppress --state-db <파일> --fingerprint <지문> --by <누구> --reason <이유> --until <2006-01-02>
  opsboard state issued --state-db <파일> --fingerprint <지문> --by <누구> --ref <참조>
  opsboard state resolve|reopen --state-db <파일> --fingerprint <지문> --by <누구> --reason <이유>
  (state 명령도 [--out <파일>] [--timeout 10m]을 받음)`

// env는 하위 명령이 바깥에서 받는 것이다.
type env struct {
	Stdout, Stderr io.Writer
	Now            func() time.Time
	Getenv         func(string) string
}

func main() {
	// 닫힌 파이프에 결과를 써도 죽지 않고 쓰기 오류를 받아 실행 기록에 남긴다.
	signal.Ignore(syscall.SIGPIPE)
	os.Exit(run(context.Background(), os.Args[1:], env{Stdout: os.Stdout, Stderr: os.Stderr, Now: time.Now, Getenv: os.Getenv}))
}

func run(ctx context.Context, args []string, e env) int {
	if len(args) > 0 {
		switch args[0] {
		case "block-report":
			return blockReport(ctx, args[1:], e)
		case "burn":
			return burn(ctx, args[1:], e)
		case "card":
			return alertCard(ctx, args[1:], e)
		case "candidates":
			return candidates(ctx, args[1:], e)
		case "cache-cost":
			return cacheCost(ctx, args[1:], e)
		case "collect":
			return collect(ctx, args[1:], e)
		case "collect-check":
			return collectCheck(ctx, args[1:], e)
		case "log-errors":
			return logErrors(ctx, args[1:], e)
		case "propose":
			return propose(ctx, args[1:], e)
		case "report":
			return report(ctx, args[1:], e)
		case "serve":
			return serve(ctx, args[1:], e)
		case "vote":
			return vote(ctx, args[1:], e)
		case "state":
			return state(ctx, args[1:], e)
		}
	}
	_, _ = fmt.Fprintln(e.Stderr, usage)
	return exitUsage
}
