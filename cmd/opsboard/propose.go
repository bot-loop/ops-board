package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/bot-loop/bot-record/record"
	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/proposal"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
)

const (
	proposeMuteSchema  = "ops-board.propose_mute.v1"
	proposeIssueSchema = "ops-board.propose_issue.v1"
)

// candidates 파일에서 근거를 찾지 못했을 때 본문에 적는 상태다.
const statusNotInFile evidence.Status = "not_in_file"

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
	if len(args) > 0 {
		switch args[0] {
		case "block":
			return proposeBlock(ctx, args[1:], e)
		case "mute":
			return proposeMute(ctx, args[1:], e)
		case "issue":
			return proposeIssue(ctx, args[1:], e)
		}
	}
	_, _ = fmt.Fprintln(e.Stderr, usage)
	return exitUsage
}

// prepareIn은 doc을 dir에 낼 준비를 하는 outcome.prepare다.
func prepareIn(dir string, doc proposal.Document) func(context.Context) (proposal.Pending, error) {
	return func(ctx context.Context) (proposal.Pending, error) {
		return proposal.Outbox{Dir: dir}.Prepare(ctx, doc)
	}
}

func proposeMute(ctx context.Context, args []string, e env) int {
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
	if err := fs.Parse(args); err != nil {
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
		res.prepare = prepareIn(o.outDir, doc)
		res.after = func(ctx context.Context) error { return markMuteProposed(ctx, o.alertsDB, fingerprint, doc.ID, now) }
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

// markMuteProposed는 문서를 낸 뒤 제안한 날짜를 남긴다. 남기지 못하면 다음 실행이 같은 ID로 다시 낸다.
func markMuteProposed(ctx context.Context, alertsDB, fingerprint, id string, now time.Time) (err error) {
	store, err := alert.Open(ctx, alertsDB)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	return store.MarkProposed(ctx, fingerprint, utcDate(now), id)
}

type proposeIssueOptions struct {
	stateDB, targets, fingerprint, by, outDir, candidates, out string
	timeout                                                    time.Duration
}

type proposeIssueOutput struct {
	Schema string `json:"schema"`
	AsOf   string `json:"as_of"`
	Rule   struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	} `json:"rule"`
	Proposal proposal.Document `json:"proposal"`
}

// proposeIssue는 사람이 고른 후보 하나의 이슈 제안을 낸다. 후보 상태는 바꾸지 않는다.
func proposeIssue(ctx context.Context, args []string, e env) int {
	var o proposeIssueOptions
	var rec recordFlags
	fs := flag.NewFlagSet("propose issue", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.stateDB, "state-db", "", "후보 상태 저장소 파일")
	fs.StringVar(&o.targets, "targets", "", "이슈 대상 규칙 파일")
	fs.StringVar(&o.fingerprint, "fingerprint", "", "후보 지문")
	fs.StringVar(&o.by, "by", "", "person:<id>")
	fs.StringVar(&o.outDir, "out-dir", "", "제안 문서를 둘 디렉터리")
	fs.StringVar(&o.candidates, "candidates", "", "candidates 결과 파일. 표본 근거를 읽는다")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.stateDB == "" || o.targets == "" || o.fingerprint == "" || !person.MatchString(o.by) ||
		o.outDir == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	if rec.dataScope == "customer" {
		_, _ = fmt.Fprintln(e.Stderr, "고객 데이터로는 제안을 만들지 않음")
		return exitUsage
	}
	targets, err := loadIssueTargets(o.targets)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("propose-issue")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run.TaskKey, run.RuleID, run.RuleVersion = "propose-issue:"+o.fingerprint, targets.ID, targets.Version
	run.OnBehalfOf = o.by
	now := e.Now().Truncate(time.Second)
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		return runProposeIssue(ctx, o, targets, now)
	})
}

func loadIssueTargets(path string) (rules.IssueTargets, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.IssueTargets{}, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	return rules.LoadIssueTargets(f)
}

// runProposeIssue는 제안을 만든다. 문서는 실행 기록과 결과를 쓴 뒤에 낸다.
func runProposeIssue(ctx context.Context, o proposeIssueOptions, targets rules.IssueTargets, now time.Time) (outcome, error) {
	fail := func(code int, err error) (outcome, error) { return outcome{code: code}, err }
	c, err := findCandidate(ctx, o.stateDB, o.fingerprint)
	if errors.Is(err, candidate.ErrNotFound) {
		return fail(exitUsage, err)
	}
	if err != nil {
		return fail(exitFail, err)
	}
	target, ok := targets.Target(c.Service)
	if !ok {
		return fail(exitUsage, fmt.Errorf("%s에 %q 서비스의 줄이 없음", targets.ID, c.Service))
	}
	ev := evidence.Evidence{Status: evidence.StatusNotRequested}
	if o.candidates != "" {
		if ev, err = candidateEvidence(o.candidates, c.Fingerprint); err != nil {
			return fail(exitFail, err)
		}
	}
	reason := fmt.Sprintf("%s 규칙의 후보를 사람이 고름(%s@%s)", c.RuleID, targets.ID, targets.Version)
	doc, err := proposal.NewIssue(c, target, ev, o.by, reason, now)
	switch {
	case errors.Is(err, proposal.ErrNotOpen), errors.Is(err, proposal.ErrNoEvidence):
		return fail(exitUsage, err)
	case err != nil:
		return fail(exitFail, err)
	}
	out := proposeIssueOutput{Schema: proposeIssueSchema, AsOf: stamp(now), Proposal: doc}
	out.Rule.ID, out.Rule.Version = targets.ID, targets.Version
	body, err := encode(out)
	if err != nil {
		return fail(exitFail, err)
	}
	return outcome{code: exitOK, body: body, counts: map[string]int64{"proposed": 1},
		proposed: &record.ProposedAction{Action: doc.ActionType, Target: target.Container,
			Reason: targets.ID + "@" + targets.Version + " " + c.Fingerprint},
		prepare: prepareIn(o.outDir, doc),
	}, nil
}

// findCandidate는 후보를 읽기만 한다. candidate.Open은 없는 파일을 만들므로 먼저 확인한다.
func findCandidate(ctx context.Context, path, fingerprint string) (r candidate.Record, err error) {
	if _, err := os.Stat(path); err != nil {
		return r, fmt.Errorf("후보 저장소 파일: %w", err)
	}
	store, err := candidate.Open(ctx, path)
	if err != nil {
		return r, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	all, err := store.List(ctx)
	if err != nil {
		return r, err
	}
	i := slices.IndexFunc(all, func(c candidate.Record) bool { return c.Fingerprint == fingerprint })
	if i < 0 {
		return r, candidate.ErrNotFound
	}
	return all[i], nil
}

// candidateEvidence는 candidates 결과 파일에서 지문이 같은 후보의 근거를 읽는다.
func candidateEvidence(path, fingerprint string) (evidence.Evidence, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return evidence.Evidence{}, fmt.Errorf("candidates 파일: %w", err)
	}
	var file struct {
		Schema     string `json:"schema"`
		Candidates []struct {
			Fingerprint string            `json:"fingerprint"`
			Evidence    evidence.Evidence `json:"evidence"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return evidence.Evidence{}, fmt.Errorf("candidates 파일: %w", err)
	}
	if file.Schema != candidatesSchema {
		return evidence.Evidence{}, fmt.Errorf("candidates 파일: schema %q", file.Schema)
	}
	for _, c := range file.Candidates {
		if c.Fingerprint == fingerprint {
			return c.Evidence, nil
		}
	}
	return evidence.Evidence{Status: statusNotInFile}, nil
}
