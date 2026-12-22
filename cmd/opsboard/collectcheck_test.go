package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/bot-record/reconcile"
	"github.com/bot-loop/ops-board/sketch"
)

const collectRuleFile = "../../rules/collect.yaml"

// alertsDB는 sketch 저장소 옆의 알림 저장소 경로다.
func alertsDB(db string) string { return db + ".alerts" }

// checkArgs의 실행 기록은 candidates와 섞이지 않게 따로 둔다.
func checkArgs(db string, more ...string) []string {
	out := append([]string{"collect-check", "--db", db, "--rules", collectRuleFile, "--alerts-db", alertsDB(db)}, recordArgs(db)...)
	out = append(out, "--spans-out", db+".check-spans.jsonl")
	return append(out, more...)
}

func checkSpans(db string) string { return db + ".check-spans.jsonl" }

func markCollected(t *testing.T, db string, at time.Time) {
	t.Helper()
	s, err := sketch.Open(t.Context(), db, sketch.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkCollected(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

type checkJSON struct {
	Day      string
	OK       bool
	Problems []reconcile.Problem
	Errors   []string
	Notices  []struct {
		ID       string `json:"notice_id"`
		Kind     string
		Subject  string
		Severity string
		Code     string
	}
}

func decodeCheck(t *testing.T, s string) checkJSON {
	t.Helper()
	var out checkJSON
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return out
}

func TestCollectCheckSeparatesStoppedFromZero(t *testing.T) {
	t.Run("stopped", func(t *testing.T) {
		// 18일 이후로 수집이 멈춰 판정 날짜(21일)의 자료가 없다.
		db := database(t, load{"a", "/x", workdays[:9], 10})
		markCollected(t, db, time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC))
		if got := runAt(t, now, args(db, "latest")...); got.code != exitUndecidable {
			t.Fatalf("candidates: %+v", got)
		}
		got := runAt(t, now, checkArgs(db)...)
		if got.code != exitProblem {
			t.Fatalf("%+v", got)
		}
		out := decodeCheck(t, got.stdout)
		want := reconcile.Problem{Bot: "ops-board", Kind: reconcile.Silent,
			Detail: "collect_stopped: 마지막 성공 2026-12-18T09:00:00Z가 3h0m0s보다 오래됨"}
		if out.OK || out.Day != "2026-12-22" || !slices.Equal(out.Problems, []reconcile.Problem{want}) {
			t.Errorf("%s", got.stdout)
		}
		if len(out.Notices) != 1 || out.Notices[0].Code != "collect_stopped" || out.Notices[0].Subject != "collect" ||
			out.Notices[0].Severity != "ticket" || out.Notices[0].Kind != "fired" {
			t.Errorf("notices: %s", got.stdout)
		}
		s := oneSpan(t, checkSpans(db))
		if err := s.Validate(nil); err != nil {
			t.Fatal(err)
		}
		wantAttrs(t, s, map[string]any{"bot.execution_status": "failure", "bot.task_key": "collect-check:2026-12-22T00:00:00Z",
			"bot.rule_id": "collect-freshness", "bot.ops_board.command": "collect-check", "bot.ops_board.problems": int64(1),
			"bot.ops_board.runs": int64(0), "bot.ops_board.received": int64(0), "bot.ops_board.notices": int64(1)})
		if s["bot.output_ref"] == nil {
			t.Error("output_ref 없음")
		}
		// 다음 실행은 문제는 그대로이고 알림은 다시 내지 않는다.
		got = runAt(t, now.Add(time.Hour), checkArgs(db)...)
		if got.code != exitProblem || len(decodeCheck(t, got.stdout).Notices) != 0 || !strings.Contains(got.stdout, `"notices":[]`) {
			t.Errorf("%+v", got)
		}
	})
	t.Run("healthy_zero", func(t *testing.T) {
		db := database(t, load{"a", "/x", workdays, 10})
		markCollected(t, db, now.Add(-10*time.Minute))
		got := runAt(t, now, args(db, "latest")...)
		if got.code != exitOK || len(decode(t, got.stdout).Candidates) != 0 {
			t.Fatalf("candidates: %+v", got)
		}
		got = runAt(t, now, checkArgs(db)...)
		want := `{"day":"2026-12-22","ok":true,"problems":[],"errors":[],"notices":[]}` + "\n"
		if got.code != exitOK || got.stdout != want {
			t.Errorf("%+v", got)
		}
		wantAttrs(t, oneSpan(t, checkSpans(db)), map[string]any{"bot.execution_status": "success", "bot.ops_board.runs": int64(1)})
	})
}

func TestCollectCheckMatchesReconcileShape(t *testing.T) {
	db := database(t)
	got := runAt(t, now, checkArgs(db)...)
	if got.code != exitProblem || !strings.Contains(got.stdout, "성공한 collect가 없음") {
		t.Fatalf("%+v", got)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(got.stdout), &top); err != nil {
		t.Fatal(err)
	}
	if keys := slices.Sorted(maps.Keys(top)); !slices.Equal(keys, []string{"day", "errors", "notices", "ok", "problems"}) {
		t.Errorf("keys = %v", keys)
	}
	var problems []map[string]any
	if err := json.Unmarshal(top["problems"], &problems); err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
	if keys := slices.Sorted(maps.Keys(problems[0])); !slices.Equal(keys, []string{"bot", "calls", "detail", "kind", "traces"}) {
		t.Errorf("problem keys = %v", keys)
	}
	var typed []reconcile.Problem
	dec := json.NewDecoder(bytes.NewReader(top["problems"]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&typed); err != nil || typed[0].Kind != reconcile.Silent {
		t.Error(typed, err)
	}
}

func TestNoticeRepeatsAfterWriteFailure(t *testing.T) {
	db := database(t)
	missing := filepath.Join(t.TempDir(), "no-such-dir", "out.json")
	if got := runAt(t, now, checkArgs(db, "--out", missing)...); got.code != exitRecord {
		t.Fatalf("%+v", got)
	}
	if got := runAt(t, now, checkArgs(db)...); got.code != exitProblem || len(decodeCheck(t, got.stdout).Notices) != 1 {
		t.Fatalf("알림을 잃음: %+v", got)
	}
	if got := runAt(t, now, checkArgs(db)...); got.code != exitProblem || len(decodeCheck(t, got.stdout).Notices) != 0 {
		t.Errorf("다시 냄: %+v", got)
	}
}

func TestCollectCheckResolves(t *testing.T) {
	db := database(t)
	if got := runAt(t, now, checkArgs(db)...); got.code != exitProblem {
		t.Fatalf("%+v", got)
	}
	markCollected(t, db, now)
	if got := runAt(t, now, checkArgs(db)...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	got := runAt(t, now.Add(4*time.Hour), checkArgs(db)...)
	out := decodeCheck(t, got.stdout)
	if got.code != exitProblem || len(out.Notices) != 1 || !strings.HasSuffix(out.Notices[0].ID, "-2-ticket") {
		t.Errorf("새 발생이 아님: %+v", got)
	}
}

func TestCollectCheckFailures(t *testing.T) {
	db := database(t)
	missing := filepath.Join(t.TempDir(), "missing.db")
	for name, c := range map[string]struct {
		args  []string
		code  int
		spans int
	}{
		"missing_db":    {checkArgs(db, "--db", missing), exitFail, 1},
		"foreign_alert": {checkArgs(db, "--alerts-db", db), exitFail, 1},
		"bad_rule":      {checkArgs(db, "--rules", ruleFile), exitUsage, 0},
		"no_rule":       {checkArgs(db, "--rules", "nope.yaml"), exitUsage, 0},
		"no_alerts_db":  {checkArgs(db, "--alerts-db", ""), exitUsage, 0},
		"bad_trigger":   {checkArgs(db, "--trigger", "cron"), exitUsage, 0},
		"positional":    {checkArgs(db, "extra"), exitUsage, 0},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "spans.jsonl")
			args := slices.Clone(c.args)
			// 마지막 값이 이긴다. 위치 인자 뒤에는 붙일 수 없어 앞에 끼운다.
			args = slices.Insert(args, len(args)-boolInt(name == "positional"), "--spans-out", path)
			got := runAt(t, now, args...)
			if got.code != c.code || got.stdout != "" || len(spans(t, path)) != c.spans {
				t.Fatalf("%+v", got)
			}
		})
	}
	for _, path := range []string{missing, alertsDB(db)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("파일을 만듦: %s %v", path, err)
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestCollectMarksRunWithoutNewDocuments(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "spans.jsonl"), serverDoc("/x", "1", collectAt.Add(-2*time.Hour)))
	if got := runAt(t, collectAt, d.args()...); got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	// 4시간 뒤의 실행은 새 문서가 없지만 성공이다.
	later := collectAt.Add(4 * time.Hour)
	got := runAt(t, later, d.args()...)
	if got.code != exitOK || decodeCollect(t, got.stdout).Files[0].DuplicateDocuments != 1 {
		t.Fatalf("%+v", got)
	}
	got = runAt(t, later.Add(time.Hour), checkArgs(d.db)...)
	if strings.Contains(got.stdout, "collect_stopped") || !strings.Contains(got.stdout, `"day":"2026-12-21"`) {
		t.Errorf("%+v", got)
	}
	wantAttrs(t, oneSpan(t, checkSpans(d.db)), map[string]any{"bot.ops_board.runs": int64(2), "bot.ops_board.received": int64(1)})
}

func TestCollectBadFileNotMarked(t *testing.T) {
	d := newCollectDirs(t)
	writeFile(t, filepath.Join(d.in, "bad.jsonl"), "not json\n")
	if got := runAt(t, collectAt, d.args()...); got.code != exitFail {
		t.Fatalf("%+v", got)
	}
	got := runAt(t, collectAt, checkArgs(d.db)...)
	if got.code != exitProblem || !strings.Contains(got.stdout, "성공한 collect가 없음") {
		t.Errorf("%+v", got)
	}
}
