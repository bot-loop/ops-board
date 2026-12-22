package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/export"
	"github.com/bot-loop/ops-board/logs"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/runrecord"
	"github.com/bot-loop/ops-board/sketch"
)

const logErrorsSchema = "ops-board.log_errors.v1"

// logMethods는 저장할 HTTP 메서드다. 로그의 속성은 외부 입력이라 아는 값만 둔다.
var logMethods = []string{"CONNECT", "DELETE", "GET", "HEAD", "OPTIONS", "PATCH", "POST", "PUT", "TRACE"}

type logErrorsOptions struct {
	week, logs, rules, stateDB, alertsDB, out string
	checkouts                                 []string
	timeout                                   time.Duration
}

// logErrorsPlan은 실행 전에 인자와 규칙 파일에서 정한 것이다.
type logErrorsPlan struct {
	rule      rules.Logs
	from, to  time.Time
	checkouts map[string]string // 서비스 → 소스 사본 경로
}

type logErrorsOutput struct {
	Schema string `json:"schema"`
	Week   string `json:"week"`
	Rule   struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	} `json:"rule"`
	Candidates []outputLogError `json:"candidates"`
	Known      int              `json:"known"`
	Alerted    int              `json:"alerted"`
	OverLimit  int              `json:"over_limit"`
	Records    int              `json:"records"`
	Unparsed   int              `json:"unparsed"`
}

type outputLogError struct {
	Fingerprint string        `json:"fingerprint"`
	Service     string        `json:"service"`
	Scope       string        `json:"scope"`
	Template    string        `json:"template"`
	Count       int           `json:"count"`
	Days        int           `json:"days"`
	FirstAt     string        `json:"first_at"`
	LastAt      string        `json:"last_at"`
	Code        logs.Location `json:"code"`
}

func logErrors(ctx context.Context, args []string, e env) int {
	var o logErrorsOptions
	var rec recordFlags
	fs := flag.NewFlagSet("log-errors", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.week, "week", "", "닫힌 ISO 주. 예: 2026-W51")
	fs.StringVar(&o.logs, "logs", "", "OTLP 로그 *.jsonl이 있는 디렉터리")
	fs.StringVar(&o.rules, "rules", "", "규칙 파일")
	fs.StringVar(&o.stateDB, "state-db", "", "후보 상태 저장소 파일. 없으면 만든다")
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일")
	fs.Func("checkout", "<서비스>=<소스 사본 경로>. 여러 번 줄 수 있음", func(v string) error {
		o.checkouts = append(o.checkouts, v)
		return nil
	})
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.week == "" || o.logs == "" || o.rules == "" || o.stateDB == "" || o.alertsDB == "" ||
		o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	if rec.dataScope == "customer" {
		_, _ = fmt.Fprintln(e.Stderr, "고객 데이터의 로그 문장은 결과와 저장소에 넣지 않음")
		return exitUsage
	}
	p, err := prepareLogErrors(o, e.Now())
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("log-errors")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run.TaskKey, run.RuleID, run.RuleVersion = "log-errors:"+o.week, p.rule.ID, p.rule.Version
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		res, err := runLogErrors(ctx, o, p, e.Now())
		switch {
		case errors.Is(err, candidate.ErrStaleDate):
			return outcome{code: exitUsage}, err
		case err != nil:
			return outcome{code: exitFail}, err
		}
		return res, nil
	})
}

// prepareLogErrors의 오류는 모두 인자나 규칙 파일의 오류다.
func prepareLogErrors(o logErrorsOptions, now time.Time) (p logErrorsPlan, err error) {
	f, err := os.Open(o.rules)
	if err != nil {
		return p, fmt.Errorf("규칙 파일: %w", err)
	}
	defer func() { _ = f.Close() }()
	if p.rule, err = rules.LoadLogs(f); err != nil {
		return p, err
	}
	if p.from, p.to, err = p.rule.Week(o.week, export.LastClosed(now, export.DefaultGrace)); err != nil {
		return p, err
	}
	if err := isDir(o.logs); err != nil {
		return p, fmt.Errorf("--logs: %w", err)
	}
	p.checkouts = map[string]string{}
	for _, s := range p.rule.Sources {
		p.checkouts[s.Service] = s.Checkout
	}
	for _, v := range o.checkouts {
		service, path, ok := strings.Cut(v, "=")
		if _, known := p.checkouts[service]; !ok || !known || path == "" {
			return p, fmt.Errorf("--checkout은 <규칙의 sources에 있는 서비스>=<경로>: %q", v)
		}
		p.checkouts[service] = path
	}
	for service, path := range p.checkouts {
		if path == "" {
			continue
		}
		if err := isDir(path); err != nil {
			return p, fmt.Errorf("%s의 checkout: %w", service, err)
		}
	}
	return p, nil
}

func isDir(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("디렉터리가 아님: %s", path)
	}
	return nil
}

// runLogErrors는 로그를 읽어 고르고 상태를 반영해 결과를 만든다. 결과는 쓰지 않는다.
func runLogErrors(ctx context.Context, o logErrorsOptions, p logErrorsPlan, now time.Time) (res outcome, err error) {
	scan, err := scanLogs(ctx, o.logs, logs.Config{
		From: p.from, To: p.to, Location: p.from.Location(),
		MaxTemplates: p.rule.MaxTemplates, MaxLineBytes: sketch.DefaultConfig().MaxDocumentBytes,
	}, os.Open)
	if err != nil {
		return res, err
	}
	alerts, err := readAlerts(ctx, o.alertsDB, p.from, p.to)
	if err != nil {
		return res, err
	}
	groups, alerted := scan.Select(p.rule.MinCount, p.rule.MinDays, alerts)
	found, details, err := describe(ctx, p, groups)
	if err != nil {
		return res, err
	}

	var applied candidate.LogResult
	// 그 주의 줄이 없으면 판정 불가라 상태를 바꾸지 않는다.
	if scan.Records > 0 {
		if applied, err = applyLogs(ctx, o.stateDB, p, found, now); err != nil {
			return res, err
		}
	}

	out := logErrorsOutput{
		Schema: logErrorsSchema, Week: o.week, Candidates: []outputLogError{},
		Known: len(applied.Known), Alerted: alerted, OverLimit: applied.OverLimit,
		Records: scan.Records, Unparsed: scan.Unparsed,
	}
	out.Rule.ID, out.Rule.Version = p.rule.ID, p.rule.Version
	created := slices.Concat(applied.New, applied.Returned)
	slices.SortFunc(created, func(a, b candidate.Record) int {
		return cmp.Or(cmp.Compare(b.LogCount, a.LogCount), cmp.Compare(b.LogDays, a.LogDays),
			cmp.Compare(a.Fingerprint, b.Fingerprint))
	})
	for _, r := range created {
		out.Candidates = append(out.Candidates, details[r.Fingerprint])
		res.fingerprints = append(res.fingerprints, r.Fingerprint)
	}
	if res.body, err = encode(out); err != nil {
		return res, err
	}
	res.counts = map[string]int64{
		"records": int64(scan.Records), "errors": int64(scan.Errors), "templates": int64(scan.Templates()),
		"alerted": int64(alerted), "known": int64(len(applied.Known)), "new": int64(len(applied.New)),
		"returned": int64(len(applied.Returned)), "over_limit": int64(applied.OverLimit), "unparsed": int64(scan.Unparsed),
	}
	res.code = exitOK
	if scan.Records == 0 {
		res.code = exitUndecidable
	}
	return res, nil
}

// scanLogs는 dir의 로그를 이름순으로 읽는다. 읽는 사이 파일 이름이 바뀌면 처음부터 다시 읽는다.
func scanLogs(ctx context.Context, dir string, cfg logs.Config, open func(string) (*os.File, error)) (*logs.Scanner, error) {
	for range maxScans {
		scan := logs.NewScanner(cfg)
		err := scanOnce(ctx, dir, time.Time{}, scan.Read, open)
		if errors.Is(err, errRotated) {
			continue
		}
		return scan, err
	}
	return nil, fmt.Errorf("%w: %d번 나열해도 같음", errRotated, maxScans)
}

// readFunc는 열어 둔 로그 한 파일을 읽는다.
type readFunc func(context.Context, io.Reader) error

// scanOnce는 dir의 로그를 이름순으로 read에 넘긴다. 마지막으로 고친 시각이 since보다 이른 파일은 건너뛴다.
func scanOnce(ctx context.Context, dir string, since time.Time, read readFunc, open func(string) (*os.File, error)) error {
	files, err := listInputs(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		if f.ModTime().Before(since) {
			continue
		}
		if err := scanFile(ctx, filepath.Join(dir, f.Name()), f, read, open); err != nil {
			return fmt.Errorf("%s: %w", f.Name(), err)
		}
	}
	return nil
}

// scanFile은 collect처럼 연 시점의 마지막 줄바꿈까지만 읽는다.
func scanFile(ctx context.Context, path string, listed fs.FileInfo, read readFunc,
	open func(string) (*os.File, error)) error {
	f, err := open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return errRotated
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(listed, info) {
		return errRotated
	}
	n, err := completeLength(f, info.Size())
	if err != nil {
		return err
	}
	return read(ctx, io.NewSectionReader(f, 0, n))
}

// readAlerts는 [from, to)와 겹치는 발생 가운데 서비스가 있는 것이다.
func readAlerts(ctx context.Context, path string, from, to time.Time) (out []logs.Alert, err error) {
	// alert.Open은 없는 파일을 만들므로, 잘못 준 경로가 알림 없음이 되지 않게 먼저 확인한다.
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("알림 저장소 파일: %w", err)
	}
	store, err := alert.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	occurrences, err := store.Occurrences(ctx, from, to)
	if err != nil {
		return nil, err
	}
	for _, o := range occurrences {
		if o.Service != "" {
			out = append(out, logs.Alert{Service: o.Service, From: o.FiredAt, To: o.ResolvedAt})
		}
	}
	return out, nil
}

// describe는 묶음마다 지문과 코드 위치를 붙여 저장할 값과 출력할 값을 만든다.
func describe(ctx context.Context, p logErrorsPlan, groups []logs.Group) ([]candidate.LogError, map[string]outputLogError, error) {
	locations := make([]logs.Location, len(groups))
	for i := range locations {
		locations[i].Status = logs.CodeNotChecked
	}
	// 사본 하나를 한 번만 훑도록 서비스마다 모아 찾는다.
	for _, source := range p.rule.Sources {
		var index []int
		var templates []string
		for i, g := range groups {
			if g.Service == source.Service {
				index, templates = append(index, i), append(templates, g.Template)
			}
		}
		if root := p.checkouts[source.Service]; root != "" && len(index) > 0 {
			got, err := logs.Locate(ctx, root, templates)
			if err != nil {
				return nil, nil, err
			}
			for j, i := range index {
				locations[i] = got[j]
			}
		}
		for _, i := range index {
			locations[i].Repo = source.Repo
		}
	}

	found := make([]candidate.LogError, len(groups))
	details := map[string]outputLogError{}
	for i, g := range groups {
		f := candidate.LogError{
			Fingerprint: logs.Fingerprint(p.rule.ID, g.Service, g.Scope, g.Template),
			Service:     g.Service, Scope: g.Scope, Template: g.Template, Count: g.Count, Days: g.Days,
		}
		if slices.Contains(logMethods, g.Method) && sketch.CheckRoute(g.Route) == nil {
			f.Method, f.Route = g.Method, g.Route
		}
		code := locations[i]
		if code.Status == logs.CodeFound {
			f.CodeRepo, f.CodeRef = code.Repo, fmt.Sprintf("%s:%d", code.Path, code.Line)
		}
		found[i] = f
		details[f.Fingerprint] = outputLogError{
			Fingerprint: f.Fingerprint, Service: g.Service, Scope: g.Scope, Template: g.Template,
			Count: g.Count, Days: g.Days, FirstAt: stamp(g.First), LastAt: stamp(g.Last), Code: code,
		}
	}
	return found, details, nil
}

func applyLogs(ctx context.Context, path string, p logErrorsPlan, found []candidate.LogError,
	now time.Time) (res candidate.LogResult, err error) {
	store, err := candidate.Open(ctx, path)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	return store.ApplyLogErrors(ctx, p.rule.ID, p.rule.Version, p.from.Format(time.DateOnly), p.rule.MaxNewPerWeek, found, now)
}
