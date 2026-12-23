package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readme(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// blocks는 text에서 언어가 lang인 코드 블록의 명령을 한 줄씩 돌려준다. 이어 쓴 줄은 붙인다.
func blocks(text, lang string) []string {
	var out []string
	for _, m := range regexp.MustCompile("(?ms)^```"+lang+"\n(.*?)^```$").FindAllStringSubmatch(text, -1) {
		joined := strings.ReplaceAll(m[1], "\\\n", " ")
		out = append(out, strings.Split(strings.TrimSpace(joined), "\n")...)
	}
	return out
}

// 「수집과 내보내기」의 명령은 로컬 스택이 만든 out/otel만 있는 작업 디렉터리에서 그대로 실행된다.
func TestReadmeCollectCommandsRun(t *testing.T) {
	_, section, _ := strings.Cut(readme(t), "\n## 수집과 내보내기\n")
	section, _, ok := strings.Cut(section, "\n### ")
	if !ok {
		t.Fatal("README에 「수집과 내보내기」 절이 없음")
	}
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("out/otel", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("out", "otel", "spans.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstLoad := false
	for _, line := range blocks(section, "sh") {
		f := strings.Fields(line)
		switch {
		case len(f) == 3 && f[0] == "mkdir" && f[1] == "-p":
			if err := os.MkdirAll(f[2], 0o750); err != nil {
				t.Fatal(err)
			}
		case len(f) > 3 && strings.Join(f[:3], " ") == "go run ./cmd/opsboard":
			firstLoad = firstLoad || strings.Contains(line, "--window 336h")
			if got := runAt(t, now, f[3:]...); got.code != exitOK {
				t.Errorf("%s\n%+v", line, got)
			}
		default:
			t.Errorf("실행할 수 없는 줄: %s", line)
		}
	}
	if !firstLoad {
		t.Error("첫 적재(--window 336h) 명령이 없음")
	}
}

// cron 예가 읽고 쓰는 경로는 README의 준비 명령이 만든다.
func TestReadmeCronPathsArePrepared(t *testing.T) {
	text := readme(t)
	setup := strings.Join(blocks(text, "sh"), "\n")
	cron := strings.Join(blocks(text, "cron"), "\n")

	rulePaths := regexp.MustCompile(`/etc/ops-board/(\S+\.yaml)`).FindAllStringSubmatch(cron, -1)
	if len(rulePaths) == 0 {
		t.Fatal("cron 예에 /etc/ops-board 규칙 파일이 없음")
	}
	for _, m := range rulePaths {
		want := "sudo install -D -m 0644 rules/" + m[1] + " " + m[0]
		if !strings.Contains(setup, want) {
			t.Errorf("설치 명령이 없음: %s", want)
		}
		if _, err := os.Stat("../../rules/" + m[1]); err != nil {
			t.Error(err)
		}
	}
	for _, dir := range []string{"/var/lib/ops-board", "/var/lib/ops-board/export"} {
		made := regexp.MustCompile(`(?m)^sudo install -d -o <수집 계정> .* ` + dir + `$`)
		if !made.MatchString(setup) {
			t.Errorf("수집 계정 소유로 만드는 명령이 없음: %s", dir)
		}
	}
}
