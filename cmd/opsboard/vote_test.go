package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/score"
)

// alertsFile은 subject마다 정한 심각도의 발생 n개를 하루 간격으로 만든다. 마지막 발생은 now 하루 전이다.
type alertsFile struct{ dir, path string }

func newAlertsFile(t *testing.T) alertsFile {
	t.Helper()
	dir := t.TempDir()
	return alertsFile{dir: dir, path: filepath.Join(dir, "alerts.db")}
}

func (a alertsFile) store(t *testing.T, use func(*alert.Store) error) {
	t.Helper()
	s, err := alert.Open(t.Context(), a.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := use(s); err != nil {
		t.Fatal(err)
	}
}

func (a alertsFile) fire(t *testing.T, subject string, sev alert.Severity, n int) string {
	t.Helper()
	a.store(t, func(s *alert.Store) error {
		for i := range n {
			at := now.Add(-time.Duration(n-i) * 24 * time.Hour)
			sig := alert.Signal{RuleID: "slo-burn", RuleVersion: "v1", Subject: subject, Service: "demo-shop",
				State: alert.Firing, Severity: sev, Code: "burn_72h_6h"}
			if err := s.Observe(t.Context(), []alert.Signal{sig}, at); err != nil {
				return err
			}
			sig.State = alert.OK
			if err := s.Observe(t.Context(), []alert.Signal{sig}, at.Add(time.Hour)); err != nil {
				return err
			}
		}
		return nil
	})
	return alert.Fingerprint("slo-burn", subject)
}

func (a alertsFile) voteArgs(fp string, occurrence int, by, value string) []string {
	return []string{"vote", "--alerts-db", a.path, "--fingerprint", fp, "--occurrence", strconv.Itoa(occurrence),
		"--by", by, "--value", value, "--scores-out", filepath.Join(a.dir, "scores.jsonl")}
}

func (a alertsFile) vote(t *testing.T, at time.Time, fp string, occurrence int, by, value string) score.Score {
	t.Helper()
	got := runAt(t, at, a.voteArgs(fp, occurrence, by, value)...)
	var out voteOutput
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatal(err)
	}
	return out.Score
}

// 결과에 투표자 id가 들어 있어 --out 파일은 만든 계정만 읽는다.
func TestVoteOutFileMode(t *testing.T) {
	a := newAlertsFile(t)
	fp := a.fire(t, "demo-shop-latency", alert.Ticket, 1)
	out := filepath.Join(a.dir, "vote.json")
	got := runAt(t, now, append(a.voteArgs(fp, 1, "person:a", "needed"), "--out", out)...)
	if got.code != exitOK {
		t.Fatalf("%+v", got)
	}
	if info, err := os.Stat(out); err != nil || info.Mode() != 0o600 {
		t.Errorf("vote --out 권한: %v %v", info, err)
	}
}

func TestRevoteKeepsScoreIdentity(t *testing.T) {
	a := newAlertsFile(t)
	fp := a.fire(t, "demo-shop-latency", alert.Ticket, 1)
	first := a.vote(t, now, fp, 1, "person:a", "needed")
	second := a.vote(t, now.Add(24*time.Hour), fp, 1, "person:a", "not_needed")
	if first.ID != second.ID || first.Name != "helpful_reaction" || second.Name != first.Name ||
		first.At != "2026-12-21T00:30:00Z" || second.At != first.At || first.Value != 1 || second.Value != 0 ||
		first.DataType != "BOOLEAN" || first.Subject != "alert:"+fp+"/1" || first.By != "person:a" {
		t.Errorf("%+v %+v", first, second)
	}
	b, err := os.ReadFile(filepath.Join(a.dir, "scores.jsonl"))
	if err != nil || strings.Count(string(b), "\n") != 2 {
		t.Errorf("%s %v", b, err)
	}
	a.store(t, func(s *alert.Store) error {
		votes, err := s.Votes(t.Context())
		if len(votes) != 1 || votes[0].Value != alert.VoteNotNeeded {
			t.Errorf("%+v", votes)
		}
		return err
	})
}

func TestVoteRejectsPerson(t *testing.T) {
	a := newAlertsFile(t)
	fp := a.fire(t, "demo-shop-latency", alert.Ticket, 1)
	for name, by := range map[string]string{
		"email":    "person:a@example.com",
		"spaces":   "person:a b",
		"no_kind":  "a",
		"upper":    "person:Upper",
		"too_long": "person:" + strings.Repeat("a", 65),
	} {
		t.Run(name, func(t *testing.T) {
			got := runAt(t, now, a.voteArgs(fp, 1, by, "needed")...)
			if got.code != exitUsage || got.stdout != "" {
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestVoteErrors(t *testing.T) {
	a := newAlertsFile(t)
	fp := a.fire(t, "demo-shop-latency", alert.Ticket, 1)
	for name, c := range map[string]struct {
		args []string
		code int
	}{
		"unknown_fingerprint": {a.voteArgs(alert.Fingerprint("a", "b"), 1, "person:a", "needed"), exitUsage},
		"unknown_occurrence":  {a.voteArgs(fp, 2, "person:a", "needed"), exitUsage},
		"zero_occurrence":     {a.voteArgs(fp, 0, "person:a", "needed"), exitUsage},
		"bad_value":           {a.voteArgs(fp, 1, "person:a", "maybe"), exitUsage},
		"no_alerts_file":      {append(a.voteArgs(fp, 1, "person:a", "needed"), "--alerts-db", filepath.Join(a.dir, "no.db")), exitFail},
		"scores_failure":      {append(a.voteArgs(fp, 1, "person:a", "needed"), "--scores-out", filepath.Join(a.path, "x")), exitRecord},
	} {
		if got := runAt(t, now, c.args...); got.code != c.code || got.stdout != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if _, err := os.Stat(filepath.Join(a.dir, "no.db")); !os.IsNotExist(err) {
		t.Errorf("알림 저장소를 만듦: %v", err)
	}
}
