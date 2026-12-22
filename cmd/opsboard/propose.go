package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/bot-loop/bot-record/record"
	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/proposal"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
)

const proposeMuteSchema = "ops-board.propose_mute.v1"

type proposeMuteOptions struct {
	alertsDB, rules, outDir, out string
	timeout                      time.Duration
}

type proposeMuteOutput struct {
	Schema string `json:"schema"`
	AsOf   string `json:"as_of"`
	Rule   struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	} `json:"rule"`
	Alerts      int                `json:"alerts"`
	Eligible    int                `json:"eligible"`
	CoolingDown int                `json:"cooling_down"`
	OverLimit   int                `json:"over_limit"`
	Rejected    int                `json:"rejected"`
	Proposal    *proposal.Document `json:"proposal"` // 낼 제안이 없으면 null
}

func propose(ctx context.Context, args []string, e env) int {
	if len(args) == 0 || args[0] != "mute" {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	var o proposeMuteOptions
	var rec recordFlags
	fs := flag.NewFlagSet("propose mute", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일")
	fs.StringVar(&o.rules, "rules", "", "규칙 파일")
	fs.StringVar(&o.outDir, "out-dir", "", "제안 문서를 둘 디렉터리")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.alertsDB == "" || o.rules == "" || o.outDir == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	if rec.dataScope == "customer" {
		_, _ = fmt.Fprintln(e.Stderr, "고객 데이터로는 제안을 만들지 않음")
		return exitUsage
	}
	rule, err := loadMuteRule(o.rules)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("propose-mute")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	now := e.Now().Truncate(time.Second)
	run.TaskKey, run.RuleID, run.RuleVersion = "propose-mute:"+utcDate(now), rule.ID, rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		res, err := runProposeMute(ctx, o, rule, now, e)
		if err != nil {
			return outcome{code: exitFail}, err
		}
		return res, nil
	})
}

func loadMuteRule(path string) (rules.Mute, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Mute{}, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadMute(f)
}

func utcDate(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// muteCandidate는 규칙을 만족한 알림이다. latest는 마지막 발생이다.
type muteCandidate struct {
	latest alert.Occurrence
	tally  rules.MuteTally
}

// runProposeMute는 제안을 하나까지 고른다. 문서는 실행 기록과 결과를 쓴 뒤에 낸다.
func runProposeMute(ctx context.Context, o proposeMuteOptions, rule rules.Mute, now time.Time, e env) (res outcome, err error) {
	// alert.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 저장소가 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.alertsDB); err != nil {
		return res, fmt.Errorf("알림 저장소 파일: %w", err)
	}
	store, err := alert.Open(ctx, o.alertsDB)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	all, err := store.Occurrences(ctx, time.Unix(0, 0), now.Add(time.Second))
	if err != nil {
		return res, err
	}
	votes, err := store.Votes(ctx)
	if err != nil {
		return res, err
	}
	proposed, err := store.LastProposed(ctx)
	if err != nil {
		return res, err
	}

	out := proposeMuteOutput{Schema: proposeMuteSchema, AsOf: stamp(now)}
	out.Rule.ID, out.Rule.Version = rule.ID, rule.Version
	var ready []muteCandidate
	for fingerprint, c := range muteHistories(all, votes) {
		tally, ok := rule.Judge(string(c.latest.Severity), c.history, now)
		if tally.Occurrences == 0 {
			continue
		}
		out.Alerts++
		if !ok {
			continue
		}
		out.Eligible++
		// 제안 날짜가 cooldown 전의 날짜보다 뒤면 아직 식지 않았다.
		if last, ok := proposed[fingerprint]; ok && last > utcDate(now.Add(-rule.Cooldown)) {
			out.CoolingDown++
			continue
		}
		ready = append(ready, muteCandidate{latest: c.latest, tally: tally})
	}
	slices.SortFunc(ready, func(a, b muteCandidate) int {
		return cmp.Or(cmp.Compare(b.tally.Occurrences, a.tally.Occurrences), cmp.Compare(a.latest.Fingerprint, b.latest.Fingerprint))
	})

	res.code = exitOK
	var action *record.ProposedAction
	if len(ready) > 0 {
		out.OverLimit = len(ready) - 1
		first := ready[0]
		doc, err := proposal.NewMute(first.latest, all, rule.Duration, rule.Reason(first.tally), now)
		switch {
		case errors.Is(err, proposal.ErrRejected):
			// 다음 알림으로 넘어가지 않는다. 사람이 원인을 본다.
			_, _ = fmt.Fprintf(e.Stderr, "%s: %v\n", first.latest.Fingerprint, err)
			out.Rejected, res.code = 1, exitFail
		case err != nil:
			return res, err
		default:
			out.Proposal = &doc
			action = &record.ProposedAction{Action: doc.ActionType, Target: "alert:" + first.latest.Fingerprint,
				Reason: rule.ID + "@" + rule.Version + " " + first.latest.Fingerprint}
		}
	}
	if res.body, err = encode(out); err != nil {
		return res, err
	}
	proposedCount := 0
	if out.Proposal != nil {
		proposedCount = 1
		fingerprint, doc := ready[0].latest.Fingerprint, *out.Proposal
		res.after = func(ctx context.Context) error { return submitMute(ctx, o, fingerprint, doc, now) }
	}
	res.proposed = action
	res.counts = map[string]int64{"alerts": int64(out.Alerts), "eligible": int64(out.Eligible), "proposed": int64(proposedCount),
		"cooling_down": int64(out.CoolingDown), "over_limit": int64(out.OverLimit), "rejected": int64(out.Rejected)}
	return res, nil
}

type muteHistory struct {
	latest  alert.Occurrence
	history []rules.MuteOccurrence
}

// muteHistories는 발생과 표를 지문마다 모은다. occurrences는 시작 시각 순서다.
func muteHistories(occurrences []alert.Occurrence, votes []alert.Vote) map[string]*muteHistory {
	type key struct {
		fingerprint string
		number      int
	}
	needed, notNeeded := map[key][]string{}, map[key][]string{}
	for _, v := range votes {
		k := key{v.Fingerprint, v.Number}
		if v.Value == alert.VoteNeeded {
			needed[k] = append(needed[k], v.Person)
		} else {
			notNeeded[k] = append(notNeeded[k], v.Person)
		}
	}
	out := map[string]*muteHistory{}
	for _, o := range occurrences {
		h := out[o.Fingerprint]
		if h == nil {
			h = &muteHistory{}
			out[o.Fingerprint] = h
		}
		if o.Number > h.latest.Number {
			h.latest = o
		}
		k := key{o.Fingerprint, o.Number}
		h.history = append(h.history, rules.MuteOccurrence{FiredAt: o.FiredAt, Needed: needed[k], NotNeeded: notNeeded[k]})
	}
	return out
}

// submitMute는 문서를 낸 뒤 제안한 날짜를 남긴다. 남기지 못하면 다음 실행이 같은 ID로 다시 낸다.
func submitMute(ctx context.Context, o proposeMuteOptions, fingerprint string, doc proposal.Document, now time.Time) (err error) {
	if err := (proposal.Outbox{Dir: o.outDir}).Submit(ctx, doc); err != nil {
		return err
	}
	store, err := alert.Open(ctx, o.alertsDB)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	return store.MarkProposed(ctx, fingerprint, utcDate(now), doc.ID)
}
