package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/internal/loopback"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/screen"
	"github.com/bot-loop/ops-board/sketch"
)

const shutdownTimeout = 5 * time.Second

type serveOptions struct {
	addr, db, stateDB, collectRules, alertsDB, candidates, proposalBase string
}

// serve는 읽기 전용 화면을 SIGINT, SIGTERM까지 연다. 판정도 쓰기도 하지 않아 실행 기록이 없다.
func serve(ctx context.Context, args []string, e env) int {
	var o serveOptions
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.addr, "addr", "", "127.0.0.1:<포트>")
	fs.StringVar(&o.db, "db", "", "sketch 저장소 파일")
	fs.StringVar(&o.stateDB, "state-db", "", "후보 상태 저장소 파일")
	fs.StringVar(&o.collectRules, "collect-rules", "", "수집 멈춤 규칙 파일")
	fs.StringVar(&o.alertsDB, "alerts-db", "", "알림 저장소 파일")
	fs.StringVar(&o.candidates, "candidates", "", "candidates 결과 파일. 표본 근거를 읽는다")
	fs.StringVar(&o.proposalBase, "proposal-base", "", "제안 링크의 앞부분")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.addr == "" || o.db == "" || o.stateDB == "" || o.collectRules == "" {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	if err := loopback.Check(o.addr); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	rule, err := loadCollectRule(o.collectRules)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", o.addr)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitFail
	}
	logger := log.New(e.Stderr, "", log.LstdFlags)
	// 포트 0이면 Host 헤더에는 실제 포트가 온다.
	host := ln.Addr().String()
	h, err := screen.Handler(loader{o: o, rule: rule, now: e.Now, log: logger}, host, o.proposalBase)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, errors.Join(err, ln.Close()))
		return exitUsage
	}
	srv := &http.Server{
		Handler: h, ErrorLog: logger,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	_, _ = fmt.Fprintf(e.Stderr, "http://%s/ 에서 화면을 엶\n", host)

	select {
	case err := <-served:
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitFail
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		logger.Printf("남은 연결을 끊음: %v", errors.Join(err, srv.Close()))
	}
	return exitOK
}

// loader는 요청마다 저장소를 읽기 전용으로 열고 닫는다.
type loader struct {
	o    serveOptions
	rule rules.Collect
	now  func() time.Time
	log  *log.Logger
}

// collect는 수집 상태를 읽는다. 읽지 못해도 화면은 내고 원인만 남긴다.
func (l loader) collect(ctx context.Context) screen.Collect {
	fresh, err := l.freshness(ctx)
	if err != nil {
		l.log.Printf("수집 상태: %v", err)
		return screen.Collect{}
	}
	return screen.Collect{Readable: true, Freshness: fresh}
}

func (l loader) freshness(ctx context.Context) (fresh rules.Freshness, err error) {
	store, err := sketch.OpenReadOnly(ctx, l.o.db, sketch.DefaultConfig())
	if err != nil {
		return fresh, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	return rules.CheckCollect(ctx, store, l.rule, l.now())
}

func (l loader) List(ctx context.Context) (screen.Page, error) {
	page := screen.Page{Collect: l.collect(ctx), ShowAlerts: l.o.alertsDB != ""}
	err := l.candidates(ctx, func(s *candidate.Store) (err error) {
		page.Candidates, err = s.List(ctx)
		return err
	})
	if err == nil && page.ShowAlerts {
		page.Alerts, err = l.openAlerts(ctx)
	}
	if err != nil {
		l.log.Printf("목록: %v", err)
	}
	return page, err
}

func (l loader) Detail(ctx context.Context, fp string) (screen.Page, error) {
	page := screen.Page{Collect: l.collect(ctx)}
	err := l.candidates(ctx, func(s *candidate.Store) error {
		all, err := s.List(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(all, func(c candidate.Record) bool { return c.Fingerprint == fp })
		if i < 0 {
			return screen.ErrNotFound
		}
		page.Candidate = all[i]
		page.History, err = s.History(ctx, fp)
		return err
	})
	if err == nil && l.o.candidates != "" {
		page.Evidence, err = fileEvidence(l.o.candidates, fp)
	}
	if err != nil && !errors.Is(err, screen.ErrNotFound) {
		l.log.Printf("상세: %v", err)
	}
	return page, err
}

func (l loader) candidates(ctx context.Context, use func(*candidate.Store) error) (err error) {
	store, err := candidate.OpenReadOnly(ctx, l.o.stateDB)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	return use(store)
}

func (l loader) openAlerts(ctx context.Context) (open []alert.Occurrence, err error) {
	store, err := alert.OpenReadOnly(ctx, l.o.alertsDB)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	now := l.now()
	all, err := store.Occurrences(ctx, now, now.Add(time.Hour))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(o alert.Occurrence) bool { return !o.ResolvedAt.IsZero() }), nil
}

// fileEvidence는 candidates 결과 파일에서 지문이 같은 후보의 근거와 파일의 as_of를 한 번에 읽는다.
// 파일이 없거나 그 지문이 없으면 nil이다. 읽지 못하는 파일은 오류다.
func fileEvidence(path, fingerprint string) (*screen.Evidence, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("candidates 파일: %w", err)
	}
	var file struct {
		Schema     string `json:"schema"`
		AsOf       string `json:"as_of"`
		Candidates []struct {
			Fingerprint string            `json:"fingerprint"`
			Evidence    evidence.Evidence `json:"evidence"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("candidates 파일: %w", err)
	}
	if file.Schema != candidatesSchema {
		return nil, fmt.Errorf("candidates 파일: schema %q", file.Schema)
	}
	for _, c := range file.Candidates {
		if c.Fingerprint == fingerprint {
			return &screen.Evidence{AsOf: file.AsOf, Evidence: c.Evidence}, nil
		}
	}
	return nil, nil
}
