package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 봇 실행의 --out 파일은 받는 쪽 계정이 그룹으로 읽는다. candidates는 TestCandidatesListsExcluded가 본다.
func TestBotResultFileMode(t *testing.T) {
	ran := func(t *testing.T, want int, got result) {
		t.Helper()
		if got.code != want || got.stdout != "" {
			t.Fatalf("%+v", got)
		}
	}
	for name, write := range map[string]func(t *testing.T, out string){
		"block-report": func(t *testing.T, out string) {
			d := newBlockReportDir(t)
			d.write(t, "", emptyGateway)
			code, stdout, stderr := d.run(t, "--out", out)
			ran(t, exitOK, result{code, stdout, stderr})
		},
		"burn": func(t *testing.T, out string) {
			d := newBurnDirs(t, &fakePrometheus{total: 1000, good: 1000})
			ran(t, exitOK, runAt(t, now, d.args("--out", out)...))
		},
		"cache-cost": func(t *testing.T, out string) {
			ran(t, exitOK, runAt(t, now, costArgs(cacheDB(t, map[string]int{"item:": 120}), "--out", out)...))
		},
		"card": func(t *testing.T, out string) {
			ran(t, exitOK, runAt(t, now, newCardDirs(t).args("--out", out)...))
		},
		"collect": func(t *testing.T, out string) {
			d := newCollectDirs(t)
			writeFile(t, filepath.Join(d.in, "spans.jsonl"), string(readFile(t, spanFixture)))
			ran(t, exitOK, runAt(t, collectAt, d.args("--out", out)...))
		},
		"collect-check": func(t *testing.T, out string) {
			ran(t, exitProblem, runAt(t, now, checkArgs(database(t), "--out", out)...))
		},
		"log-errors": func(t *testing.T, out string) {
			l := logFixture(t, weekLog(t))
			ran(t, exitOK, runAt(t, afterWeek, l.args("--out", out)...))
		},
		"propose block": func(t *testing.T, out string) {
			b := newBlockDir(t)
			b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
			ran(t, exitOK, runAt(t, blockAt, b.args("--out", out)...))
		},
		"propose mute": func(t *testing.T, out string) {
			a := newAlertsFile(t)
			a.noisy(t, "demo-shop-latency", 4)
			ran(t, exitOK, runAt(t, now, a.proposeArgs("--out", out)...))
		},
		"propose issue": func(t *testing.T, out string) {
			f := newIssueFixture(t)
			ran(t, exitOK, runAt(t, now, f.args(f.slow, "--out", out)...))
		},
		"report": func(t *testing.T, out string) {
			d, _ := reportFixture(t)
			ran(t, exitOK, runAt(t, now, d.args("2026-W51", "--out", out)...))
		},
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "result.json")
			write(t, out)
			if info, err := os.Stat(out); err != nil || info.Mode() != 0o640 {
				t.Errorf("결과 파일 권한: %v %v", info, err)
			}
		})
	}
}
