package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/metrics"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
)

const burnOutputSchema = "ops-board.burn.v1"

type burnOptions struct {
	prometheus, alertmanager, rules, alertsDB, out string
	timeout                                        time.Duration
}

type burnOutput struct {
	Schema string `json:"schema"`
	AsOf   string `json:"as_of"`
	Rule   struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	} `json:"rule"`
	SLOs    []rules.BurnResult `json:"slos"`
	Notices []alert.Notice     `json:"notices"`
	Muted   []mutedNotice      `json:"muted"`
	// MuteChecked는 음소거 목록을 읽었는지다. false면 notices에 음소거한 것이 섞일 수 있다.
	MuteChecked bool `json:"mute_checked"`
}

type mutedNotice struct {
	Notice    alert.Notice `json:"notice"`
	SilenceID string       `json:"silence_id"`
	Until     string       `json:"until"`
}

func burn(ctx context.Context, args []string, e env) int {
	var o burnOptions
	var rec recordFlags
	fs := flag.NewFlagSet("burn", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.prometheus, "prometheus", "", "Prometheus 주소")
	fs.StringVar(&o.alertmanager, "alertmanager", "", "Alertmanager 주소. 없으면 음소거를 확인하지 않는다")
	fs.StringVar(&o.rules, "rules", "", "규칙 파일")
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일. 없으면 만든다")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.prometheus == "" || o.rules == "" || o.alertsDB == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	rule, err := loadBurnRule(o.rules)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	prometheus, err := metrics.NewPrometheus(o.prometheus, e.Getenv("OPSBOARD_PROMETHEUS_TOKEN"), nil)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	var silences alert.Silences
	if o.alertmanager != "" {
		am, err := alert.NewAlertmanager(o.alertmanager, e.Getenv("OPSBOARD_ALERTMANAGER_TOKEN"), nil)
		if err != nil {
			_, _ = fmt.Fprintln(e.Stderr, err)
			return exitUsage
		}
		silences = am
	}
	run := rec.run("burn")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	now := e.Now().Truncate(time.Second)
	run.TaskKey, run.RuleID, run.RuleVersion = "burn:"+stamp(now.Truncate(time.Minute)), rule.ID, rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		res, err := runBurn(ctx, o, prometheus, silences, rule, now, e)
		if err != nil {
			return outcome{code: exitFail}, err
		}
		return res, nil
	})
}

func loadBurnRule(path string) (rules.Burn, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Burn{}, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadBurn(f)
}

// burnSignal은 판정 하나를 알림 신호로 바꾼다. 판정하지 못한 것은 앞 상태를 그대로 둔다.
func burnSignal(rule rules.Burn, r rules.BurnResult) alert.Signal {
	s := alert.Signal{RuleID: rule.ID, RuleVersion: rule.Version, Subject: r.ID, Service: r.Service,
		State: alert.Unknown, Code: r.Code}
	switch r.Verdict {
	case rules.BurnPage, rules.BurnStopped:
		s.State, s.Severity = alert.Firing, alert.Page
	case rules.BurnTicket:
		s.State, s.Severity = alert.Firing, alert.Ticket
	case rules.BurnOK:
		s.State = alert.OK
	}
	return s
}

// activeSilences는 음소거 목록이다. 읽지 못하면 알림을 모두 낸다. 음소거를 놓치는 쪽이 호출을 놓치는 쪽보다 안전하다.
func activeSilences(ctx context.Context, silences alert.Silences, e env) ([]alert.Silence, bool) {
	if silences == nil {
		return nil, false
	}
	active, err := silences.Active(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(e.Stderr, "음소거를 확인하지 못해 알림을 그대로 냄: %v\n", err)
		return nil, false
	}
	return active, true
}

// runBurn은 모든 조회가 성공한 뒤에만 알림 저장소를 연다. 창 일부만으로 해소하지 않는다.
func runBurn(ctx context.Context, o burnOptions, q metrics.Querier, silences alert.Silences, rule rules.Burn,
	now time.Time, e env) (res outcome, err error) {
	results, err := rules.EvaluateBurn(ctx, q, rule, now)
	if err != nil {
		return res, err
	}
	verdicts := map[rules.BurnVerdict]int64{}
	signals := make([]alert.Signal, len(results))
	for i, r := range results {
		verdicts[r.Verdict]++
		signals[i] = burnSignal(rule, r)
	}

	active, checked := activeSilences(ctx, silences, e)

	alerts, err := alert.Open(ctx, o.alertsDB)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, alerts.Close()) }()
	if err := alerts.Observe(ctx, signals, now); err != nil {
		return res, err
	}
	due, err := alerts.Due(ctx, rule.ID)
	if err != nil {
		return res, err
	}
	out := burnOutput{Schema: burnOutputSchema, AsOf: stamp(now), SLOs: results, Notices: []alert.Notice{},
		Muted: []mutedNotice{}, MuteChecked: checked}
	out.Rule.ID, out.Rule.Version = rule.ID, rule.Version
	for _, n := range due {
		id, ok := alert.Muted(n, active, now)
		if !ok {
			out.Notices = append(out.Notices, n)
			continue
		}
		if err := alerts.RecordMuted(ctx, n, id, now); err != nil {
			return res, err
		}
		// Due의 kind는 음소거한 적이 있으면 mute_expired다. 지금 막혀 있는 알림에는 쓰지 않는다.
		n.Kind = alert.KindMuted
		i := slices.IndexFunc(active, func(s alert.Silence) bool { return s.ID == id })
		out.Muted = append(out.Muted, mutedNotice{Notice: n, SilenceID: id, Until: stamp(active[i].EndsAt)})
	}
	body, err := encode(out)
	if err != nil {
		return res, err
	}
	res = outcome{code: exitOK, body: body, counts: map[string]int64{
		"slos": int64(len(results)), "page": verdicts[rules.BurnPage], "ticket": verdicts[rules.BurnTicket],
		"stopped": verdicts[rules.BurnStopped], "low_traffic": verdicts[rules.BurnLowTraffic],
		"no_data": verdicts[rules.BurnNoData], "notices": int64(len(out.Notices)),
		"muted": int64(len(out.Muted)),
	}}
	if verdicts[rules.BurnNoData] > 0 {
		res.code = exitUndecidable
	}
	if notices := out.Notices; len(notices) > 0 {
		res.after = func(ctx context.Context) error { return markNotified(ctx, o.alertsDB, notices, now) }
	}
	return res, nil
}
