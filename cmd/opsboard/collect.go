package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/export"
	"github.com/bot-loop/ops-board/runrecord"
	"github.com/bot-loop/ops-board/sketch"
)

const collectSchema = "ops-board.collect.v1"

// maxScans는 회전 때문에 입력 디렉터리를 처음부터 다시 나열하는 상한이다.
const maxScans = 3

// maxWindow는 sketch가 한 번에 읽는 범위의 상한이다.
const maxWindow = 840 * time.Hour

var errRotated = errors.New("나열한 입력 파일의 이름이 바뀜")

var fileModes = map[string]fs.FileMode{"0600": 0o600, "0640": 0o640, "0644": 0o644}

type collectOptions struct {
	in, db, exportDir, fileMode, out string
	window, keep, timeout            time.Duration
}

type collectOutput struct {
	Schema       string        `json:"schema"`
	Files        []collectFile `json:"files"` // 읽은 순서. 다시 나열해 또 읽은 파일은 또 들어감
	ExportFile   string        `json:"export_file"`
	PrunedRows   int64         `json:"pruned_rows"`
	RemovedFiles int           `json:"removed_files"`
}

// collectFile은 파일 하나를 넣은 sketch.Report다.
type collectFile struct {
	Name               string       `json:"name"`
	Documents          int64        `json:"documents"`
	DuplicateDocuments int64        `json:"duplicate_documents"`
	EmptyDocuments     int64        `json:"empty_documents"`
	Spans              int64        `json:"spans"`
	NotServer          int64        `json:"not_server"`
	DuplicateSpans     int64        `json:"duplicate_spans"`
	BadTime            int64        `json:"bad_time"`
	TooOld             int64        `json:"too_old"`
	TooNew             int64        `json:"too_new"`
	NoService          int64        `json:"no_service"`
	NoRoute            int64        `json:"no_route"`
	RawRoute           int64        `json:"raw_route"`
	NoMethod           int64        `json:"no_method"`
	KeyLimit           int64        `json:"key_limit"`
	Accepted           int64        `json:"accepted"`
	Cache              collectCache `json:"cache"`
}

type collectCache struct {
	Spans          int64 `json:"spans"`
	DuplicateSpans int64 `json:"duplicate_spans"`
	BadTime        int64 `json:"bad_time"`
	TooOld         int64 `json:"too_old"`
	TooNew         int64 `json:"too_new"`
	TooLong        int64 `json:"too_long"`
	NoService      int64 `json:"no_service"`
	BadPrefix      int64 `json:"bad_prefix"`
	NoHit          int64 `json:"no_hit"`
	KeyLimit       int64 `json:"key_limit"`
	Accepted       int64 `json:"accepted"`
}

func collect(ctx context.Context, args []string, e env) int {
	var o collectOptions
	var rec recordFlags
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	fs.StringVar(&o.in, "in", "", "*.jsonl이 있는 디렉터리")
	fs.StringVar(&o.db, "db", "", "sketch 저장소 파일. 없으면 만든다")
	fs.StringVar(&o.exportDir, "export-dir", "", "내보낼 디렉터리. 만들지 않는다")
	fs.DurationVar(&o.window, "window", 48*time.Hour, "마지막으로 닫힌 창부터 거꾸로 내보낼 길이")
	fs.StringVar(&o.fileMode, "file-mode", "0640", "0600, 0640, 0644")
	fs.DurationVar(&o.keep, "keep", 168*time.Hour, "내보낸 파일을 두는 기간")
	fs.StringVar(&o.out, "out", "", "결과 파일. 없으면 stdout")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "실행 상한")
	rec.register(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || o.in == "" || o.db == "" || o.exportDir == "" || o.timeout <= 0 || rec.missing() {
		_, _ = fmt.Fprintln(e.Stderr, usage)
		return exitUsage
	}
	mode, err := checkCollect(o)
	if err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	run := rec.run("collect")
	if err := runrecord.Check(run); err != nil {
		_, _ = fmt.Fprintln(e.Stderr, err)
		return exitUsage
	}
	now := e.Now()
	to := export.LastClosed(now, export.DefaultGrace)
	run.TaskKey = "collect:" + stamp(to)
	opts := export.Options{From: to.Add(-o.window), To: to, AsOf: now, Grace: export.DefaultGrace, Mode: mode}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	return recorded(ctx, e, run, rec.spansOut, o.out, func(ctx context.Context) (outcome, error) {
		res, err := runCollect(ctx, o, opts, e.Now)
		if err != nil {
			return outcome{code: exitFail}, err
		}
		return res, nil
	})
}

// checkCollect의 오류는 모두 인자의 오류다.
func checkCollect(o collectOptions) (fs.FileMode, error) {
	mode, ok := fileModes[o.fileMode]
	if !ok {
		return 0, fmt.Errorf("--file-mode: 0600, 0640, 0644만 받음: %q", o.fileMode)
	}
	if o.window < time.Hour || o.window > maxWindow || o.window%time.Hour != 0 {
		return 0, fmt.Errorf("--window: 1h~840h의 정시 단위만 받음: %s", o.window)
	}
	if o.keep < o.window {
		return 0, fmt.Errorf("--keep: --window(%s) 이상이어야 함: %s", o.window, o.keep)
	}
	info, err := os.Stat(o.in)
	if err != nil {
		return 0, fmt.Errorf("--in: %w", err)
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("--in: 디렉터리가 아님: %s", o.in)
	}
	return mode, nil
}

// runCollect는 넣기, 내보내기, 정리를 차례로 하고 셋이 모두 끝나면 성공을 표시한다. 앞이 실패하면 뒤를 하지 않는다.
func runCollect(ctx context.Context, o collectOptions, opts export.Options, now func() time.Time) (res outcome, err error) {
	store, err := sketch.Open(ctx, o.db, sketch.DefaultConfig())
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()

	out := collectOutput{Schema: collectSchema, ExportFile: export.FileName(opts.To)}
	if out.Files, err = ingestDir(ctx, store, o.in, opts.AsOf, os.Open); err != nil {
		return res, err
	}
	sum, err := export.WriteFile(ctx, filepath.Join(o.exportDir, out.ExportFile), store, opts)
	if err != nil {
		return res, err
	}
	if out.PrunedRows, err = store.Prune(ctx, opts.AsOf); err != nil {
		return res, err
	}
	if out.RemovedFiles, err = export.PruneFiles(o.exportDir, opts.AsOf.Add(-o.keep), out.ExportFile); err != nil {
		return res, err
	}
	if err := store.MarkCollected(ctx, now()); err != nil {
		return res, err
	}
	body, err := encode(out)
	if err != nil {
		return res, err
	}
	return outcome{code: exitOK, body: body, counts: summarizeCollect(out.Files, sum)}, nil
}

// ingestDir은 dir의 입력 파일을 이름순으로 넣는다. 나열한 파일의 이름이 바뀌면 처음부터 다시 나열한다.
// 깨진 파일이 있어도 나머지는 넣고, 그 파일들의 오류를 모아 돌려준다.
func ingestDir(ctx context.Context, store *sketch.Store, dir string, now time.Time,
	open func(string) (*os.File, error)) ([]collectFile, error) {
	var read []collectFile
	for range maxScans {
		bad, err := ingestOnce(ctx, store, dir, now, open, &read)
		if errors.Is(err, errRotated) {
			continue
		}
		return read, errors.Join(err, bad)
	}
	return nil, fmt.Errorf("%w: %d번 나열해도 같음", errRotated, maxScans)
}

// ingestOnce는 한 번 나열해 넣는다. bad는 깨진 파일의 오류, err는 더 읽을 수 없는 오류다.
func ingestOnce(ctx context.Context, store *sketch.Store, dir string, now time.Time,
	open func(string) (*os.File, error), read *[]collectFile) (bad, err error) {
	files, err := listInputs(dir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("--in에 *.jsonl 파일이 없음: %s", dir)
	}
	for _, f := range files {
		r, err := ingestFile(ctx, store, filepath.Join(dir, f.Name()), f, now, open)
		switch {
		case errors.Is(err, sketch.ErrBadDocument), errors.Is(err, sketch.ErrDocumentTooLarge):
			bad = errors.Join(bad, fmt.Errorf("%s: %w", f.Name(), err))
		case err != nil:
			return bad, fmt.Errorf("%s: %w", f.Name(), err)
		default:
			*read = append(*read, fileReport(f.Name(), r))
		}
	}
	return bad, nil
}

// listInputs는 점으로 시작하지 않는 일반 *.jsonl 파일을 이름순으로 돌려준다.
func listInputs(dir string) ([]fs.FileInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("--in 읽기: %w", err)
	}
	var files []fs.FileInfo
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".jsonl") || !e.Type().IsRegular() {
			continue
		}
		// Info는 지금의 파일을 읽는다. 연 파일과 대조해 이름이 바뀐 것을 알아낸다.
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errRotated
		}
		if err != nil {
			return nil, fmt.Errorf("--in 읽기: %w", err)
		}
		files = append(files, info)
	}
	return files, nil
}

// ingestFile은 연 시점의 크기 안에서 마지막 줄바꿈까지만 넣는다. 그 뒤는 쓰는 중인 줄이다.
func ingestFile(ctx context.Context, store *sketch.Store, path string, listed fs.FileInfo, now time.Time,
	open func(string) (*os.File, error)) (sketch.Report, error) {
	f, err := open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return sketch.Report{}, errRotated
	}
	if err != nil {
		return sketch.Report{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return sketch.Report{}, err
	}
	if !os.SameFile(listed, info) {
		return sketch.Report{}, errRotated
	}
	n, err := completeLength(f, info.Size())
	if err != nil {
		return sketch.Report{}, err
	}
	return store.IngestOTLP(ctx, io.NewSectionReader(f, 0, n), now)
}

// completeLength는 앞 size바이트에서 마지막 줄바꿈까지의 길이다. 줄바꿈이 없으면 0이다.
func completeLength(r io.ReaderAt, size int64) (int64, error) {
	buf := make([]byte, 64<<10)
	for end := size; end > 0; {
		start := max(end-int64(len(buf)), 0)
		chunk := buf[:end-start]
		if _, err := r.ReadAt(chunk, start); err != nil {
			return 0, fmt.Errorf("마지막 줄 찾기: %w", err)
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

func fileReport(name string, r sketch.Report) collectFile {
	return collectFile{
		Name: name, Documents: r.Documents, DuplicateDocuments: r.DuplicateDocuments, EmptyDocuments: r.EmptyDocuments,
		Spans: r.Spans, NotServer: r.NotServer, DuplicateSpans: r.DuplicateSpans,
		BadTime: r.BadTime, TooOld: r.TooOld, TooNew: r.TooNew,
		NoService: r.NoService, NoRoute: r.NoRoute, RawRoute: r.RawRoute, NoMethod: r.NoMethod, KeyLimit: r.KeyLimit,
		Accepted: r.Accepted, Cache: collectCache(r.Cache),
	}
}

// summarizeCollect는 실행 기록에 남길 수다. rejected는 서버 span 가운데 집계에 넣지 못한 것으로,
// 서버가 아닌 span과 중복 span은 넣지 않는다.
func summarizeCollect(files []collectFile, sum export.Summary) map[string]int64 {
	counts := map[string]int64{
		"files": int64(len(files)), "documents": 0, "duplicate_documents": 0, "spans": 0, "accepted": 0, "rejected": 0,
		"export_rows": int64(sum.Rows), "empty_windows": int64(sum.EmptyWindows),
	}
	for _, f := range files {
		counts["documents"] += f.Documents
		counts["duplicate_documents"] += f.DuplicateDocuments
		counts["spans"] += f.Spans
		counts["accepted"] += f.Accepted
		counts["rejected"] += f.BadTime + f.TooOld + f.TooNew + f.NoService + f.NoRoute + f.RawRoute + f.NoMethod + f.KeyLimit
	}
	return counts
}
