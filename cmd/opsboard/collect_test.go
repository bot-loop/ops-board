package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/export"
	"github.com/bot-loop/ops-board/sketch"
)

const (
	spanFixture = "../../export/testdata/spans.jsonl"
	goldenFile  = "../../export/testdata/endpoint-window.v1.golden.jsonl"
)

// collectAt은 고정 span 파일의 골든 출력과 같은 시각이다.
var collectAt = time.Date(2026, 12, 21, 4, 10, 0, 0, time.UTC)

type collectDirs struct{ in, out, db, spans string }

func newCollectDirs(t *testing.T) collectDirs {
	t.Helper()
	root := t.TempDir()
	d := collectDirs{in: filepath.Join(root, "in"), out: filepath.Join(root, "export"),
		db: filepath.Join(root, "s.db"), spans: filepath.Join(root, "spans.jsonl")}
	for _, dir := range []string{d.in, d.out} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func (d collectDirs) args(more ...string) []string {
	return append([]string{"collect", "--in", d.in, "--db", d.db, "--export-dir", d.out, "--window", "3h",
		"--bot-version", "test", "--trigger", "schedule", "--data-scope", "internal", "--spans-out", d.spans}, more...)
}

// exported는 to가 04:00인 내보내기 파일의 경로다.
func (d collectDirs) exported() string {
	return filepath.Join(d.out, export.FileName(collectAt.Truncate(time.Hour)))
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func decodeCollect(t *testing.T, s string) collectOutput {
	t.Helper()
	var out collectOutput
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err, s)
	}
	return out
}

// serverDoc은 end에 끝난 100ms 서버 span 하나를 담은 문서 한 줄이다.
func serverDoc(route, spanID string, end time.Time) string {
	return fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"a"}}]},`+
		`"scopeSpans":[{"spans":[{"traceId":"t","spanId":%q,"kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
		`"attributes":[{"key":"http.route","value":{"stringValue":%q}},{"key":"http.request.method","value":{"stringValue":"GET"}}]}]}]}]}`+"\n",
		spanID, end.Add(-100*time.Millisecond).UnixNano(), end.UnixNano(), route)
}

func TestCollectWritesGoldenExport(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), string(readFile(t, spanFixture)))
	got := runAt(t, collectAt, d.args()...)
	if got.code != exitOK || got.stderr != "" {
		t.Fatalf("%+v", got)
	}
	if b, want := readFile(t, d.exported()), readFile(t, goldenFile); string(b) != string(want) {
		t.Fatalf("골든과 다름\n got: %s\nwant: %s", b, want)
	}
	info, err := os.Stat(d.exported())
	if err != nil || info.Mode() != 0o640 {
		t.Fatal("기본 권한", info, err)
	}
	out := decodeCollect(t, got.stdout)
	if out.Schema != "ops-board.collect.v1" || out.ExportFile != "endpoint-window.v1.20261221T040000Z.jsonl" ||
		len(out.Files) != 1 || out.Files[0].Name != "spans.jsonl" || out.PrunedRows != 0 || out.RemovedFiles != 0 {
		t.Fatalf("%s", got.stdout)
	}
	f := out.Files[0]
	if f.Documents == 0 || f.Accepted == 0 {
		t.Fatalf("%+v", f)
	}
	s := oneSpan(t, d.spans)
	wantAttrs(t, s, map[string]any{
		"bot.task_key": "collect:2026-12-21T04:00:00Z", "bot.execution_status": "success",
		"bot.ops_board.command": "collect", "bot.ops_board.files": int64(1),
		"bot.ops_board.documents": f.Documents, "bot.ops_board.duplicate_documents": int64(0),
		"bot.ops_board.spans": f.Spans, "bot.ops_board.accepted": f.Accepted,
		"bot.ops_board.rejected":    f.BadTime + f.TooOld + f.TooNew + f.NoService + f.NoRoute + f.RawRoute + f.NoMethod + f.KeyLimit,
		"bot.ops_board.export_rows": int64(3), "bot.ops_board.empty_windows": int64(1),
	})
	if _, ok := s["bot.rule_id"]; ok {
		t.Fatal("규칙 id가 있음")
	}
}

func TestCollectOptions(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), string(readFile(t, spanFixture)))
	out := filepath.Join(t.TempDir(), "summary.json")
	got := runAt(t, collectAt, d.args("--file-mode", "0644", "--out", out)...)
	if got.code != exitOK || got.stdout != "" {
		t.Fatalf("%+v", got)
	}
	info, err := os.Stat(d.exported())
	if err != nil || info.Mode() != 0o644 {
		t.Fatal(info, err)
	}
	if decodeCollect(t, string(readFile(t, out))).Schema != collectSchema {
		t.Fatal("요약 파일")
	}
}

func TestCollectUsage(t *testing.T) {
	d := newCollectDirs(t)
	notDir := filepath.Join(t.TempDir(), "f")
	writeFile(t, notDir, "")
	for name, more := range map[string][]string{
		"no_in":          {"--in", ""},
		"missing_in":     {"--in", filepath.Join(d.in, "none")},
		"in_is_file":     {"--in", notDir},
		"no_db":          {"--db", ""},
		"no_export_dir":  {"--export-dir", ""},
		"no_bot_version": {"--bot-version", ""},
		"bad_trigger":    {"--trigger", "cron"},
		"window_zero":    {"--window", "0s"},
		"window_partial": {"--window", "90m"},
		"window_long":    {"--window", "841h", "--keep", "900h"},
		"keep_short":     {"--window", "3h", "--keep", "2h"},
		"mode_666":       {"--file-mode", "0666"},
		"mode_text":      {"--file-mode", "rw"},
		"timeout":        {"--timeout", "0s"},
		"positional":     {"extra"},
		"unknown_flag":   {"--nope"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, collectAt, d.args(more...)...)
			if got.code != exitUsage || got.stdout != "" || got.stderr == "" {
				t.Fatalf("%+v", got)
			}
			if _, err := os.Stat(d.db); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("실행 전 오류인데 저장소를 만듦", err)
			}
			if spans(t, d.spans) != nil {
				t.Fatal("실행 전 오류인데 span이 남음")
			}
		})
	}
}

func TestCollectIgnoresPartialLastLine(t *testing.T) {
	d := newCollectDirs(t)
	path := filepath.Join(d.in, "spans.jsonl")
	next := serverDoc("/later", "l", collectAt.Add(-30*time.Minute))
	// 앞부분을 64KiB보다 길게 잘라 여러 조각을 거슬러 찾게 한다.
	partial := next[:len(next)/2] + strings.Repeat(" ", 200<<10)
	writeFile(t, path, string(readFile(t, spanFixture))+partial)
	got := runAt(t, collectAt, d.args()...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	if string(readFile(t, d.exported())) != string(readFile(t, goldenFile)) {
		t.Fatal("골든과 다름")
	}
	// 줄이 다 써지면 다음 실행에서 읽는다.
	writeFile(t, path, string(readFile(t, spanFixture))+next)
	got = runAt(t, collectAt, d.args()...)
	if got.code != exitOK || !strings.Contains(string(readFile(t, d.exported())), `"route":"/later"`) {
		t.Fatalf("%+v", got)
	}
}

func TestCompleteLength(t *testing.T) {
	long := strings.Repeat("x", 100<<10)
	for name, c := range map[string]struct {
		in   string
		want int
	}{
		"empty":      {"", 0},
		"no_newline": {long, 0},
		"whole":      {"a\nb\n", 4},
		"partial":    {"a\nbc", 2},
		"far_back":   {"a\n" + long, 2},
	} {
		got, err := completeLength(strings.NewReader(c.in), int64(len(c.in)))
		if err != nil || got != int64(c.want) {
			t.Error(name, got, err)
		}
	}
	// 연 시점보다 파일이 짧아졌으면 오류다.
	if _, err := completeLength(strings.NewReader("a\n"), 10); err == nil {
		t.Error("줄어든 파일을 성공으로 냄")
	}
}

func TestCollectTwiceSameExport(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), string(readFile(t, spanFixture)))
	for range 2 {
		if got := runAt(t, collectAt, d.args()...); got.code != exitOK {
			t.Fatalf("%+v", got)
		}
		if string(readFile(t, d.exported())) != string(readFile(t, goldenFile)) {
			t.Fatal("골든과 다름")
		}
	}
	second := spans(t, d.spans)[1]
	if second["bot.ops_board.accepted"] != int64(0) || second["bot.ops_board.duplicate_documents"] != second["bot.ops_board.documents"] {
		t.Fatal(second)
	}
}

func openStore(t *testing.T, path string) *sketch.Store {
	t.Helper()
	s, err := sketch.Open(t.Context(), path, sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

// routes는 01시부터 04시까지 저장된 라우트다.
func routes(t *testing.T, s *sketch.Store) []string {
	t.Helper()
	snap, err := s.Snapshot(t.Context(), collectAt.Add(-4*time.Hour).Truncate(time.Hour), collectAt.Truncate(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, w := range snap.Windows {
		out = append(out, w.Route)
	}
	slices.Sort(out)
	return out
}

func TestCollectRescansAfterRotation(t *testing.T) {
	end := collectAt.Add(-30 * time.Minute)
	for name, recreate := range map[string]bool{"gone": false, "replaced": true} {
		t.Run(name, func(t *testing.T) {
			d := newCollectDirs(t)
			current := filepath.Join(d.in, "spans.jsonl")
			writeFile(t, current, serverDoc("/old", "1", end))
			rotated := false
			// 나열한 뒤 열기 전에 Collector가 파일을 회전한다.
			open := func(path string) (*os.File, error) {
				if !rotated {
					rotated = true
					if err := os.Rename(current, filepath.Join(d.in, "spans-1.jsonl")); err != nil {
						t.Fatal(err)
					}
					if recreate {
						writeFile(t, current, serverDoc("/new", "2", end))
					}
				}
				return os.Open(path)
			}
			s := openStore(t, d.db)
			read, err := ingestDir(t.Context(), s, d.in, collectAt, open)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"/old"}
			if recreate {
				want = []string{"/new", "/old"}
			}
			if got := routes(t, s); !slices.Equal(got, want) || len(read) != len(want) {
				t.Fatal(got, read)
			}
		})
	}
}

func TestCollectGivesUpRotation(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), serverDoc("/x", "1", collectAt))
	calls := 0
	_, err := ingestDir(t.Context(), openStore(t, d.db), d.in, collectAt, func(string) (*os.File, error) {
		calls++
		return nil, fs.ErrNotExist
	})
	if !errors.Is(err, errRotated) || calls != 3 {
		t.Fatal(err, calls)
	}
}

func TestCollectFailsOnOpenError(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), serverDoc("/x", "1", collectAt))
	_, err := ingestDir(t.Context(), openStore(t, d.db), d.in, collectAt, func(string) (*os.File, error) {
		return nil, fs.ErrPermission
	})
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "spans.jsonl") {
		t.Fatal(err)
	}
}

func TestCollectBadFileSkipsExport(t *testing.T) {
	for name, bad := range map[string]string{
		"bad_document": "{}\n{broken\n",
		"too_large":    "{}\n" + strings.Repeat(" ", 32<<20+1) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			d := newCollectDirs(t)
			// 깨진 파일이 이름순으로 앞이어도 뒤 파일은 넣는다.
			writeFile(t, filepath.Join(d.in, "a-bad.jsonl"), bad)
			writeFile(t, filepath.Join(d.in, "spans.jsonl"), string(readFile(t, spanFixture)))
			got := runAt(t, collectAt, d.args()...)
			if got.code != exitFail || got.stdout != "" || !strings.Contains(got.stderr, "a-bad.jsonl") ||
				!strings.Contains(got.stderr, "2번째 줄") {
				t.Fatalf("%+v", got)
			}
			if list, err := os.ReadDir(d.out); err != nil || len(list) != 0 {
				t.Fatal("내보냄", list, err)
			}
			if len(routes(t, openStore(t, d.db))) == 0 {
				t.Fatal("정상 파일을 넣지 않음")
			}
			wantAttrs(t, oneSpan(t, d.spans), map[string]any{"bot.execution_status": "failure"})
		})
	}
}

func TestCollectFailsWithoutInput(t *testing.T) {
	d := newCollectDirs(t)
	doc := serverDoc("/x", "1", collectAt)
	writeFile(t, filepath.Join(d.in, ".hidden.jsonl"), doc)
	writeFile(t, filepath.Join(d.in, "spans.json"), doc)
	sub := filepath.Join(d.in, "sub.jsonl")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sub, "spans.jsonl"), doc)
	got := runAt(t, collectAt, d.args()...)
	if got.code != exitFail || got.stdout != "" || !strings.Contains(got.stderr, "*.jsonl 파일이 없음") {
		t.Fatalf("%+v", got)
	}
	if list, err := os.ReadDir(d.out); err != nil || len(list) != 0 {
		t.Fatal("내보냄", list, err)
	}
}

func TestCollectFailures(t *testing.T) {
	for name, c := range map[string]struct {
		setup  func(t *testing.T, d *collectDirs)
		status string
		more   []string
	}{
		// collect는 --export-dir을 만들지 않는다.
		"no_export_dir": {setup: func(_ *testing.T, d *collectDirs) { d.out = filepath.Join(d.out, "none") }, status: "failure"},
		"bad_db":        {setup: func(t *testing.T, d *collectDirs) { writeFile(t, d.db, strings.Repeat("x", 4096)) }, status: "failure"},
		"timeout":       {setup: func(*testing.T, *collectDirs) {}, status: "timeout", more: []string{"--timeout", "1ns"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newCollectDirs(t)
			writeFile(t, filepath.Join(d.in, "spans.jsonl"), string(readFile(t, spanFixture)))
			c.setup(t, &d)
			got := runAt(t, collectAt, d.args(c.more...)...)
			if got.code != exitFail || got.stdout != "" || got.stderr == "" {
				t.Fatalf("%+v", got)
			}
			wantAttrs(t, oneSpan(t, d.spans), map[string]any{"bot.execution_status": c.status})
		})
	}
}

func TestCollectPrunesAfterExport(t *testing.T) {
	d := newCollectDirs(t)
	// 04:04에는 마지막으로 닫힌 시각이 03:00이고, 840시간 범위의 첫 창은 보관 기간(35일)을 막 지났다.
	now := time.Date(2026, 12, 21, 4, 4, 0, 0, time.UTC)
	from := time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC).Add(-840 * time.Hour)
	s, err := sketch.Open(t.Context(), d.db, sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(serverDoc("/oldest", "1", from.Add(time.Minute))), from.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), "{}\n")
	old := export.FileName(from)
	writeFile(t, filepath.Join(d.out, old), "")
	writeFile(t, filepath.Join(d.out, "notes.txt"), "")

	got := runAt(t, now, d.args("--window", "840h", "--keep", "840h")...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	out := decodeCollect(t, got.stdout)
	if out.PrunedRows != 1 || out.RemovedFiles != 1 {
		t.Fatalf("%s", got.stdout)
	}
	if !strings.Contains(string(readFile(t, filepath.Join(d.out, out.ExportFile))), `"route":"/oldest"`) {
		t.Fatal("내보내기 전에 지움")
	}
	list, err := os.ReadDir(d.out)
	if err != nil || len(list) != 2 || list[0].Name() != out.ExportFile || list[1].Name() != "notes.txt" {
		t.Fatal(list, err)
	}
}

func TestCollectReportsEmptyDocuments(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), `{"resourceSpans":null}`+"\n")
	got := runAt(t, collectAt, d.args()...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	out := decodeCollect(t, got.stdout)
	if len(out.Files) != 1 || out.Files[0].EmptyDocuments != 1 || !strings.Contains(got.stdout, `"empty_documents":1`) {
		t.Fatalf("%s", got.stdout)
	}
}
