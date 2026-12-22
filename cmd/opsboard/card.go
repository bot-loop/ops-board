package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/card"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/metrics"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
)

var errUnknownFingerprint = errors.New("없는 지문")

type cardOptions struct {
	alertsDB, fingerprint, rules, burnRules, prometheus, tempo, out string
	timeout                                                         time.Duration
}

func alertCard(ctx context.Context, args []string, e env) int {
	var o cardOptions
	var rec recordFlags
	fs := flag.NewFlagSet("card", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일")
	fs.StringVar(&o.fingerprint, "fingerprint", "", "알림 지문")
	fs.StringVar(&o.rules, "rules", "", "카드 규칙 파일")
	fs.StringVar(&o.burnRules, "burn-rules", "", "번레이트 규칙 파일")
	fs.StringVar(&o.prometheus, "prometheus", "", "Prometheus 주소")
	fs.StringVar(&o.tempo, "tempo", "", "Tempo 주소. 없으면 traces는 not_configured")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	digest, err := hex.DecodeString(o.fingerprint)
	if fs.NArg() > 0 || o.alertsDB == "" || err != nil || len(digest) != 32 || o.rules == "" || o.burnRules == "" ||
		o.prometheus == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	rule, err := loadCardRule(o.rules)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	burnRule, err := loadBurnRule(o.burnRules)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	src, err := cardSources(o, e)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("card")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	now := e.Now().Truncate(time.Second)
	run.TaskKey, run.RuleID, run.RuleVersion = "card:"+o.fingerprint, rule.ID, rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		occurrence, err := lastOccurrence(ctx, o.alertsDB, o.fingerprint)
		if errors.Is(err, errUnknownFingerprint) {
			return outcome{code: exitUsage}, err
		}
		if err != nil {
			return outcome{code: exitFail}, err
		}
		return buildCard(card.Build(ctx, src, rule, burnRule, occurrence, now), e.Stderr)
	})
}

func loadCardRule(path string) (rules.Card, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Card{}, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadCard(f)
}

func cardSources(o cardOptions, e env) (card.Sources, error) {
	var src card.Sources
	prometheus, err := metrics.NewPrometheus(o.prometheus, e.Getenv("OPSBOARD_PROMETHEUS_TOKEN"), nil)
	if err != nil {
		return src, err
	}
	src.Metrics = prometheus
	if o.tempo != "" {
		tempo, err := evidence.NewTempo(o.tempo, e.Getenv("OPSBOARD_TEMPO_TOKEN"), nil)
		if err != nil {
			return src, err
		}
		src.Traces = tempo
	}
	return src, nil
}

// lastOccurrence는 지문의 번호가 가장 큰 발생이다. 열린 발생이 있으면 그것이다.
func lastOccurrence(ctx context.Context, path, fingerprint string) (last alert.Occurrence, err error) {
	// alert.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 저장소가 되지 않게 먼저 확인한다.
	if _, err := os.Stat(path); err != nil {
		return last, fmt.Errorf("저장소 파일: %w", err)
	}
	alerts, err := alert.Open(ctx, path)
	if err != nil {
		return last, err
	}
	defer func() { err = errors.Join(err, alerts.Close()) }()
	all, err := alerts.Occurrences(ctx, time.Unix(0, 0), time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		return last, err
	}
	for _, o := range all {
		if o.Fingerprint == fingerprint && o.Number > last.Number {
			last = o
		}
	}
	if last.Number == 0 {
		return last, fmt.Errorf("%w: %s", errUnknownFingerprint, fingerprint)
	}
	return last, nil
}

// buildCard는 카드를 결과로 만든다. 항목의 조회 실패는 stderr에 경고하고 종료 코드는 0이다.
func buildCard(c card.Card, stderr io.Writer) (outcome, error) {
	counts := map[string]int64{"items_ok": 0, "items_empty": 0, "items_failed": 0, "items_not_configured": 0}
	names := []string{"series", "traces", "compare", "deploys", "pods"}
	for i, s := range c.Items.States() {
		counts["items_"+string(s.Status)]++
		if s.Status == card.Failed {
			_, _ = fmt.Fprintf(stderr, "경고: %s 조회 실패: %s\n", names[i], s.Reason)
		}
	}
	body, err := encode(c)
	if err != nil {
		return outcome{code: exitFail}, err
	}
	return outcome{code: exitOK, body: body, counts: counts}, nil
}
