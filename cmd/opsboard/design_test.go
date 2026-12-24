package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/proposal"
)

// designLine은 설계 문서에서 re에 맞는 한 줄의 첫 묶음을 돌려준다.
func designLine(t *testing.T, name, re string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "design", name))
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile("(?m)"+re).FindAllStringSubmatch(string(b), -1)
	if len(found) != 1 {
		t.Fatalf("%s에서 %s에 맞는 줄이 %d개", name, re, len(found))
	}
	return found[0][1]
}

// v0.1에 적은 candidates의 실행 중 종료 코드 2 조건은 모두 실제로 2를 내고 span을 하나 남긴다.
func TestDesignCandidatesExitUsage(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	if got := runAt(t, now, args(db, "latest")...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	kolkata := file(t, "kolkata.yaml", strings.ReplaceAll(string(readFile(t, ruleFile)), "Asia/Seoul", "Asia/Kolkata"))
	cases := map[string]struct {
		args []string
		msg  string
	}{
		"주말":             {args(db, "2026-12-20"), "업무일"},
		"닫히지 않은 날짜":      {args(db, "2026-12-22"), "닫히지"},
		"마지막 판정보다 이른 날짜": {args(db, "2026-12-18"), "2026-12-18"},
		"하루 경계가 UTC 정시가 아닌 규칙 시간대": {args(db, "2026-12-21", "--rules", kolkata), "Asia/Kolkata"},
	}
	documented := strings.Split(designLine(t, "v0.1.md", "^  - `candidates`: (.+)$"), ", ")
	slices.Sort(documented)
	if want := slices.Sorted(maps.Keys(cases)); !slices.Equal(documented, want) {
		t.Errorf("문서 %q, 확인한 조건 %q", documented, want)
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "spans.jsonl")
			got := runAt(t, now, append(c.args, "--spans-out", path)...)
			if got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, c.msg) {
				t.Fatalf("%+v", got)
			}
			wantAttrs(t, oneSpan(t, path), map[string]any{"bot.execution_status": "failure"})
		})
	}
}

// v0.1 「저장 순서」의 4(결과 쓰기)와 5(제안 준비)는 실패하면 proposed를 0으로 고친다고 적는다.
func TestDesignProposedOnFailure(t *testing.T) {
	broken := writerFunc(func([]byte) (int, error) { return 0, errors.New("broken") })
	for name, c := range map[string]struct {
		step   string
		stdout writerFunc
		dir    string
	}{
		"write":   {`^4\. (결과를 stdout.+)$`, broken, t.TempDir()},
		"prepare": {`^5\. (낼 제안이.+)$`, func(p []byte) (int, error) { return len(p), nil }, filepath.Join(t.TempDir(), "file", "no")},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "prepare" {
				writeFile(t, filepath.Dir(c.dir), "") // 폴더 자리에 파일이 있어 준비가 실패한다
			}
			r, job := proposeRun(c.dir, proposal.Document{ID: "id"}, nil)
			path := filepath.Join(t.TempDir(), "spans.jsonl")
			var stderr strings.Builder
			if code := recorded(t.Context(), env{Stdout: c.stdout, Stderr: &stderr, Now: time.Now}, r, path, "", job); code != exitRecord {
				t.Fatalf("%d %s", code, stderr.String())
			}
			wantAttrs(t, oneSpan(t, path), map[string]any{"bot.execution_status": "failure",
				"bot.ops_board.proposed": int64(0), "bot.proposed_action": nil})
			if line := designLine(t, "v0.1.md", c.step); !strings.Contains(line, "`proposed`를 0으로 고침") {
				t.Errorf("문서에 없음: %s", line)
			}
		})
	}
}

// block-report는 알림 저장소의 내용을 고치지 않지만 WAL 부속 파일을 남긴다. v0.3이 그 파일을 적는다.
func TestDesignBlockReportWALFiles(t *testing.T) {
	d := newBlockReportDir(t, blockReportWeekStart.Add(time.Hour))
	d.write(t, "", emptyGateway)
	before, content := fileNames(t, d.dir), readFile(t, d.alerts())
	d.report(t)
	if !bytes.Equal(content, readFile(t, d.alerts())) {
		t.Error("알림 저장소가 바뀜")
	}
	line := designLine(t, "v0.3.md", "^- (저장소는 `alert.OpenReadOnly`로 엶.+)$")
	var left []string
	for _, name := range fileNames(t, d.dir) {
		if slices.Contains(before, name) || name == filepath.Base(d.spans()) {
			continue
		}
		suffix := strings.TrimPrefix(name, filepath.Base(d.alerts()))
		left = append(left, suffix)
		if !strings.Contains(line, "`"+suffix+"`") {
			t.Errorf("문서에 없는 파일이 남음: %s", name)
		}
	}
	if !slices.Equal(left, []string{"-shm", "-wal"}) {
		t.Errorf("남은 파일 %v", left)
	}
}
