package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bot-loop/ops-board/candidate"
)

type listJSON struct {
	Schema     string
	Candidates []struct {
		Fingerprint string
		ID          string `json:"endpoint_id"`
		State       string
		ReturnCount int    `json:"return_count"`
		IssueRef    string `json:"issue_ref"`
		Until       string `json:"suppressed_until"`
	}
}

func stateRun(t *testing.T, args ...string) listJSON {
	t.Helper()
	got := runAt(t, now, append([]string{"state"}, args...)...)
	if got.code != exitOK || got.stderr != "" {
		t.Fatalf("%v: %+v", args, got)
	}
	var out listJSON
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("%v: %s", err, got.stdout)
	}
	if out.Schema != candidateListSchema {
		t.Errorf("schema = %s", out.Schema)
	}
	return out
}

func candidatesRun(t *testing.T, db, date string) candidatesJSON {
	t.Helper()
	got := runAt(t, now, args(db, date)...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	return decode(t, got.stdout)
}

func TestStateCommandsChangeCandidates(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400}, load{"b", "/y", workdays, 400})
	first := candidatesRun(t, db, "2026-12-17")
	if len(first.Candidates) != 2 {
		t.Fatalf("%+v", first)
	}
	c := first.Candidates[0]
	if c.State != "open" || !c.New || c.Returned || c.ReturnCount != 0 || len(c.Fingerprint) != 64 {
		t.Fatalf("%+v", c)
	}
	x, y := c.Fingerprint, first.Candidates[1].Fingerprint
	on := []string{"--state-db", stateDB(db), "--by", "kim"}
	cmd := func(name, fp string, more ...string) []string {
		return append(append([]string{name, "--fingerprint", fp}, on...), more...)
	}

	got := stateRun(t, cmd("suppress", x, "--reason", "배치", "--until", "2027-03-31")...)
	if len(got.Candidates) != 1 || got.Candidates[0].State != "suppressed" || got.Candidates[0].Until != "2027-03-31" {
		t.Fatalf("%+v", got)
	}
	got = stateRun(t, cmd("issued", y, "--ref", "issue:7")...)
	if len(got.Candidates) != 1 || got.Candidates[0].State != "issued" || got.Candidates[0].IssueRef != "issue:7" {
		t.Fatalf("%+v", got)
	}
	next := runAt(t, now, args(db, "2026-12-18")...)
	out := decode(t, next.stdout)
	if next.code != exitOK || len(out.Candidates) != 0 || len(out.Excluded) != 2 ||
		out.Excluded[0].Reason != "suppressed" || out.Excluded[0].Ref != "" ||
		out.Excluded[1].Reason != "issued" || out.Excluded[1].Ref != "issue:7" {
		t.Fatalf("%+v", next)
	}

	stateRun(t, cmd("reopen", x, "--reason", "다시 봄")...)
	stateRun(t, cmd("resolve", y, "--reason", "고침")...)
	// 이미 판정한 날짜를 다시 실행하면 사람이 닫은 후보는 빠진 채로 남는다.
	rerun := candidatesRun(t, db, "2026-12-18")
	if len(rerun.Candidates) != 1 || len(rerun.Excluded) != 1 || rerun.Excluded[0].Reason != "resolved" {
		t.Fatalf("%+v", rerun)
	}
	last := candidatesRun(t, db, "2026-12-21")
	if len(last.Candidates) != 2 {
		t.Fatalf("%+v", last)
	}
	if a, b := last.Candidates[0], last.Candidates[1]; a.New || a.Returned || !b.Returned || b.ReturnCount != 1 || b.New {
		t.Fatalf("%+v %+v", a, b)
	}

	all := stateRun(t, "list", "--state-db", stateDB(db))
	if len(all.Candidates) != 2 || all.Candidates[0].ID != "endpoint:a/GET /x" || all.Candidates[1].ReturnCount != 1 {
		t.Fatalf("%+v", all)
	}
	if none := stateRun(t, "list", "--state-db", stateDB(db), "--state", "resolved"); none.Candidates == nil || len(none.Candidates) != 0 {
		t.Fatalf("%+v", none)
	}
	outPath := filepath.Join(t.TempDir(), "list.json")
	if res := runAt(t, now, "state", "list", "--state-db", stateDB(db), "--out", outPath); res.code != exitOK || res.stdout != "" {
		t.Fatalf("%+v", res)
	}
	if b, err := os.ReadFile(outPath); err != nil || !strings.Contains(string(b), x) {
		t.Fatal(string(b), err)
	}
	// 사람 id가 들어갈 수 있는 결과는 그룹에 열지 않는다.
	if info, err := os.Stat(outPath); err != nil || info.Mode() != 0o600 {
		t.Errorf("state --out 권한: %v %v", info, err)
	}
}

func TestStateExitCodes(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	fp := candidatesRun(t, db, "2026-12-21").Candidates[0].Fingerprint
	on := stateDB(db)
	missing := filepath.Join(t.TempDir(), "missing.db")
	full := []string{"state", "resolve", "--state-db", on, "--fingerprint", fp, "--by", "kim", "--reason", "r"}
	with := func(more ...string) []string { return append(full[:len(full):len(full)], more...) }
	for name, c := range map[string]struct {
		args []string
		code int
		msg  string
	}{
		"no_subcommand":   {[]string{"state"}, exitUsage, "state"},
		"unknown":         {[]string{"state", "drop", "--state-db", on}, exitUsage, "state"},
		"no_state_db":     {[]string{"state", "list"}, exitUsage, "state"},
		"bad_state":       {[]string{"state", "list", "--state-db", on, "--state", "closed"}, exitUsage, "state"},
		"no_fingerprint":  {[]string{"state", "resolve", "--state-db", on, "--by", "kim", "--reason", "r"}, exitUsage, "state"},
		"no_until":        {[]string{"state", "suppress", "--state-db", on, "--fingerprint", fp, "--by", "kim", "--reason", "r"}, exitUsage, "state"},
		"foreign_flag":    {with("--until", "2027-01-01"), exitUsage, "until"},
		"positional":      {with("extra"), exitUsage, "state"},
		"timeout_zero":    {with("--timeout", "0s"), exitUsage, "state"},
		"not_found":       {with("--fingerprint", strings.Repeat("0", 64)), exitUsage, "지문"},
		"bad_decision":    {with("--reason", "a\tb"), exitUsage, "reason"},
		"bad_transition":  {[]string{"state", "reopen", "--state-db", on, "--fingerprint", fp, "--by", "kim", "--reason", "r"}, exitUsage, "open"},
		"missing_db":      {[]string{"state", "list", "--state-db", missing}, exitFail, "missing.db"},
		"sketch_db":       {[]string{"state", "list", "--state-db", db}, exitFail, "스키마"},
		"deadline":        {with("--timeout", "1ns"), exitFail, "deadline"},
		"candidates_same": {args(db, "latest", "--state-db", db), exitFail, "스키마"},
		"stale_date":      {args(db, "2026-12-18"), exitUsage, "이른 날짜"},
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, c.args...)
			if got.code != c.code || got.stdout != "" || !strings.Contains(got.stderr, c.msg) {
				t.Fatalf("%+v", got)
			}
		})
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("없는 저장소를 만듦: %v", err)
	}
	if got := stateRun(t, "list", "--state-db", on); got.Candidates[0].State != "open" {
		t.Errorf("%+v", got)
	}
}

// 사람이 닫은 뒤 같은 판정 날짜를 다시 실행하면 excluded로만 남고, 실행 기록도 남는다.
func TestCandidatesRerunAfterResolve(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	fp := candidatesRun(t, db, "2026-12-18").Candidates[0].Fingerprint
	stateRun(t, "resolve", "--state-db", stateDB(db), "--fingerprint", fp, "--by", "kim", "--reason", "고침")

	again := runAt(t, now, args(db, "2026-12-18")...)
	out := decode(t, again.stdout)
	if again.code != exitOK || len(out.Candidates) != 0 || len(out.Excluded) != 1 ||
		out.Excluded[0].Reason != "resolved" || out.Excluded[0].Ref != "" {
		t.Fatalf("%+v", again)
	}
	if r := openCandidates(t, stateDB(db))[0]; r.State != candidate.StateResolved || r.ReturnCount != 0 || r.ResolvedOn != "2026-12-18" {
		t.Fatalf("%+v", r)
	}

	next := candidatesRun(t, db, "2026-12-21")
	if len(next.Candidates) != 1 || !next.Candidates[0].Returned || next.Candidates[0].ReturnCount != 1 {
		t.Fatalf("%+v", next)
	}
}

// openCandidates는 저장한 후보를 모두 읽는다.
func openCandidates(t *testing.T, path string) []candidate.Record {
	t.Helper()
	store, err := candidate.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	records, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestStateListShowsBothKinds(t *testing.T) {
	db := database(t, load{"a", "/x", workdays, 400})
	candidatesRun(t, db, "2026-12-21")
	store, err := candidate.Open(t.Context(), stateDB(db))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.ApplyLogErrors(t.Context(), "silent-error", "v", "2026-12-14", 5, []candidate.LogError{
		{Fingerprint: strings.Repeat("f", 64), Service: "z", Template: "boom", Count: 6, Days: 2}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	got := runAt(t, now, "state", "list", "--state-db", stateDB(db))
	var out struct{ Candidates []map[string]any }
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil || len(out.Candidates) != 2 {
		t.Fatal(got, err)
	}
	for _, c := range out.Candidates {
		slow := c["kind"] == "slow_endpoint"
		for key, onSlow := range map[string]bool{"endpoint_id": true, "level_ms": true, "slow_days": true, "service": false,
			"scope": false, "template": false, "log_count": false, "log_days": false} {
			if _, ok := c[key]; ok != (slow == onSlow) {
				t.Errorf("%v: %s 있음 = %v", c["kind"], key, ok)
			}
		}
		if _, ok := c["code"]; ok || !slow && c["kind"] != "log_error" {
			t.Errorf("%v", c)
		}
	}
}
