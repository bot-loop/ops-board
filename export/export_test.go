package export

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

func at(h, m int) time.Time { return time.Date(2026, 12, 21, h, m, 0, 0, time.UTC) }

var golden = Options{From: at(1, 0), To: at(4, 0), AsOf: at(4, 10), Grace: DefaultGrace}

func loaded(t *testing.T) *sketch.Store {
	t.Helper()
	s, err := sketch.Open(t.Context(), filepath.Join(t.TempDir(), "s.db"), sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	f, err := os.Open("testdata/spans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := s.IngestOTLP(t.Context(), f, at(4, 10)); err != nil {
		t.Fatal(err)
	}
	return s
}

func goldenBytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/endpoint-window.v1.golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGoldenExport(t *testing.T) {
	var buf bytes.Buffer
	sum, err := Write(t.Context(), &buf, loaded(t), golden)
	if err != nil {
		t.Fatal(err)
	}
	if sum != (Summary{Rows: 3, EmptyWindows: 1}) {
		t.Errorf("summary = %+v", sum)
	}
	if want := goldenBytes(t); !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("골든과 다름\n got: %s\nwant: %s", buf.Bytes(), want)
	}
}

func TestWriteRejectsOpenWindow(t *testing.T) {
	s := loaded(t)
	o := golden
	o.To = LastClosed(o.AsOf, o.Grace).Add(time.Hour)
	var buf bytes.Buffer
	if _, err := Write(t.Context(), &buf, s, o); !errors.Is(err, ErrWindowOpen) || buf.Len() != 0 {
		t.Fatal(err, buf.Len())
	}
	// 유예 안쪽: 04:04에는 04:00에 끝난 창이 아직 열려 있음
	o = golden
	o.AsOf = at(4, 4)
	if _, err := Write(t.Context(), &buf, s, o); !errors.Is(err, ErrWindowOpen) || buf.Len() != 0 {
		t.Fatal(err, buf.Len())
	}
}

func TestWriteRejectsBadOptions(t *testing.T) {
	s := loaded(t)
	negative, noAsOf := golden, golden
	negative.Grace, noAsOf.AsOf = -time.Second, time.Time{}
	for _, o := range []Options{negative, noAsOf} {
		var buf bytes.Buffer
		if _, err := Write(t.Context(), &buf, s, o); !errors.Is(err, ErrBadOptions) || buf.Len() != 0 {
			t.Error(err, buf.Len())
		}
	}
}

func TestWriteMarksEmptyWindows(t *testing.T) {
	var buf bytes.Buffer
	if _, err := Write(t.Context(), &buf, loaded(t), golden); err != nil {
		t.Fatal(err)
	}
	header, rows, _ := strings.Cut(buf.String(), "\n")
	if !strings.Contains(header, `"window_start":"2026-12-21T02:00:00Z","window_end":"2026-12-21T03:00:00Z","received_spans":0,`) {
		t.Errorf("머리글에 빈 02시 창이 없음: %s", header)
	}
	if strings.Contains(rows, `"window_start":"2026-12-21T02:00:00Z"`) {
		t.Errorf("빈 창의 창 줄이 있음: %s", rows)
	}
}

func TestWriteFileKeepsOldFileOnError(t *testing.T) {
	s := loaded(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "out.jsonl")
	if _, err := WriteFile(t.Context(), path, s, golden); err != nil {
		t.Fatal(err)
	}
	check := func(entries int) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b, goldenBytes(t)) {
			t.Fatal("기존 파일이 바뀜", err)
		}
		list, err := os.ReadDir(dir)
		if err != nil || len(list) != entries {
			t.Fatal("임시 파일이 남음", list, err)
		}
	}
	check(1)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := WriteFile(canceled, path, s, golden); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	check(1)
	// 이름 바꾸기 실패: 대상이 디렉터리
	blocked := filepath.Join(dir, "blocked")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFile(t.Context(), blocked, s, golden); err == nil {
		t.Fatal("디렉터리를 덮어씀")
	}
	check(2)
}

// umask는 프로세스 전체에 걸리므로 이 패키지의 테스트는 병렬로 돌리지 않는다.
func TestWriteFileMode(t *testing.T) {
	for name, c := range map[string]struct {
		umask      int
		mode, want fs.FileMode
	}{
		"default_0600":    {0o277, 0, 0o600},
		"0600":            {0o277, 0o600, 0o600},
		"0640_with_umask": {0o077, 0o640, 0o640},
		"0644_with_umask": {0o077, 0o644, 0o644},
	} {
		t.Run(name, func(t *testing.T) {
			s := loaded(t)
			path := filepath.Join(t.TempDir(), "out.jsonl")
			old := syscall.Umask(c.umask)
			defer syscall.Umask(old)
			o := golden
			o.Mode = c.mode
			if _, err := WriteFile(t.Context(), path, s, o); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode() != c.want {
				t.Fatal(info.Mode(), err)
			}
		})
	}
}

func TestWriteFileRejectsMode(t *testing.T) {
	s := loaded(t)
	for name, mode := range map[string]fs.FileMode{
		"world_writable": 0o666,
		"group_writable": 0o660,
		"executable":     0o700,
		"setgid":         0o640 | fs.ModeSetgid,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			o := golden
			o.Mode = mode
			if _, err := WriteFile(t.Context(), filepath.Join(dir, "out.jsonl"), s, o); !errors.Is(err, ErrBadOptions) {
				t.Fatal(err)
			}
			if list, err := os.ReadDir(dir); err != nil || len(list) != 0 {
				t.Fatal("파일이 생김", list, err)
			}
		})
	}
}
