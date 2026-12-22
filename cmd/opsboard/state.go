package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/rules"
)

const candidateListSchema = "ops-board.candidate_list.v1"

type stateOptions struct {
	stateDB, state, fingerprint, by, reason, ref, until, out string
	timeout                                                  time.Duration
}

type stateOutput struct {
	Schema     string        `json:"schema"`
	Candidates []outputState `json:"candidates"`
}

type outputState struct {
	Fingerprint     string          `json:"fingerprint"`
	ID              string          `json:"endpoint_id"`
	RuleID          string          `json:"rule_id"`
	State           candidate.State `json:"state"`
	LevelMS         float64         `json:"level_ms"`
	SlowDays        int             `json:"slow_days"`
	FirstSeenOn     string          `json:"first_seen_on"`
	LastSeenOn      string          `json:"last_seen_on"`
	ReturnCount     int             `json:"return_count"`
	ReturnedOn      string          `json:"returned_on,omitempty"`
	ResolvedOn      string          `json:"resolved_on,omitempty"`
	SuppressedBy    string          `json:"suppressed_by,omitempty"`
	SuppressReason  string          `json:"suppress_reason,omitempty"`
	SuppressedUntil string          `json:"suppressed_until,omitempty"`
	IssueRef        string          `json:"issue_ref,omitempty"`
	ChangedAt       string          `json:"changed_at"`
}

// stateFlags는 하위 명령마다 필수인 인자다. --state-db는 모두에 필수다.
var stateFlags = map[string][]string{
	"list":     nil,
	"suppress": {"fingerprint", "by", "reason", "until"},
	"issued":   {"fingerprint", "by", "ref"},
	"resolve":  {"fingerprint", "by", "reason"},
	"reopen":   {"fingerprint", "by", "reason"},
}

func state(ctx context.Context, args []string, e env) int {
	var required []string
	ok := len(args) > 0
	if ok {
		required, ok = stateFlags[args[0]]
	}
	if !ok {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	command := args[0]

	var o stateOptions
	fs := flag.NewFlagSet("state "+command, flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.stateDB, "state-db", "", "후보 상태 저장소 파일")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	if command == "list" {
		fs.StringVar(&o.state, "state", "", "이 상태만")
	}
	targets := map[string]*string{"fingerprint": &o.fingerprint, "by": &o.by, "reason": &o.reason, "ref": &o.ref, "until": &o.until}
	for _, name := range required {
		fs.StringVar(targets[name], name, "", "필수")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	missing := slices.ContainsFunc(required, func(name string) bool { return *targets[name] == "" })
	states := []candidate.State{candidate.StateOpen, candidate.StateSuppressed, candidate.StateIssued, candidate.StateResolved}
	badState := o.state != "" && !slices.Contains(states, candidate.State(o.state))
	if fs.NArg() > 0 || o.stateDB == "" || o.timeout <= 0 || missing || badState {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	if err := runState(ctx, command, o, e); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		if errors.Is(err, candidate.ErrNotFound) || errors.Is(err, candidate.ErrBadTransition) ||
			errors.Is(err, candidate.ErrBadDecision) {
			return exitUsage
		}
		return exitFail
	}
	return exitOK
}

// runState는 결정을 반영하고 그 후보를 낸다. list는 상태가 맞는 후보를 모두 낸다.
func runState(ctx context.Context, command string, o stateOptions, e env) (err error) {
	// candidate.Open은 없는 파일을 만들므로, 잘못 준 경로가 빈 목록이 되지 않게 먼저 확인한다.
	if _, err := os.Stat(o.stateDB); err != nil {
		return fmt.Errorf("상태 저장소 파일: %w", err)
	}
	store, err := candidate.Open(ctx, o.stateDB)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()

	now := e.Now()
	switch command {
	case "suppress":
		err = store.Suppress(ctx, o.fingerprint, o.by, o.reason, o.until, now)
	case "issued":
		err = store.MarkIssued(ctx, o.fingerprint, o.by, o.ref, now)
	case "resolve":
		err = store.Resolve(ctx, o.fingerprint, o.by, o.reason, now)
	case "reopen":
		err = store.Reopen(ctx, o.fingerprint, o.by, o.reason, now)
	}
	if err != nil {
		return err
	}
	var states []candidate.State
	if o.state != "" {
		states = []candidate.State{candidate.State(o.state)}
	}
	records, err := store.List(ctx, states...)
	if err != nil {
		return err
	}
	out := stateOutput{Schema: candidateListSchema, Candidates: []outputState{}}
	for _, r := range records {
		if command != "list" && r.Fingerprint != o.fingerprint {
			continue
		}
		out.Candidates = append(out.Candidates, outputState{
			Fingerprint: r.Fingerprint, ID: rules.EndpointID(r.Key), RuleID: r.RuleID, State: r.State,
			LevelMS: r.LevelMS, SlowDays: r.SlowDays, FirstSeenOn: r.FirstSeenOn, LastSeenOn: r.LastSeenOn,
			ReturnCount: r.ReturnCount, ReturnedOn: r.ReturnedOn, ResolvedOn: r.ResolvedOn,
			SuppressedBy: r.SuppressedBy, SuppressReason: r.SuppressReason, SuppressedUntil: r.SuppressedUntil,
			IssueRef: r.IssueRef, ChangedAt: stamp(r.ChangedAt),
		})
	}
	return emit(o.out, out, e.Stdout)
}
