package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/local/accesslog"
	"github.com/bot-loop/ops-board/proposal"
)

const blockRuleFile = "../../rules/block.yaml"

var blockAt = time.Date(2026, 12, 28, 1, 0, 30, 0, time.UTC)

type blockDir struct{ dir string }

func (b blockDir) logs() string      { return filepath.Join(b.dir, "access") }
func (b blockDir) alerts() string    { return filepath.Join(b.dir, "alerts.db") }
func (b blockDir) proposals() string { return filepath.Join(b.dir, "proposals") }
func (b blockDir) spans() string     { return filepath.Join(b.dir, "spans.jsonl") }

func newBlockDir(t *testing.T) blockDir {
	t.Helper()
	b := blockDir{t.TempDir()}
	if err := os.Mkdir(b.logs(), 0o700); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b blockDir) args(more ...string) []string {
	return append([]string{"propose", "block", "--logs", b.logs(), "--rules", blockRuleFile, "--alerts-db", b.alerts(),
		"--out-dir", b.proposals(), "--spans-out", b.spans(), "--bot-version", "test", "--trigger", "schedule",
		"--data-scope", "internal"}, more...)
}

// rule은 edits로 바꾼 사본 규칙 파일의 인자다.
func (b blockDir) rule(t *testing.T, edits ...string) []string {
	t.Helper()
	data, err := os.ReadFile(blockRuleFile)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(s, edits[i]) {
			t.Fatalf("없는 문자열: %q", edits[i])
		}
		s = strings.Replace(s, edits[i], edits[i+1], 1)
	}
	path := filepath.Join(b.dir, "block.yaml")
	writeFile(t, path, s)
	return []string{"--rules", path}
}

func attacker(ip string, requests int) accesslog.Attacker {
	return accesslog.Attacker{IP: netip.MustParseAddr(ip), Path: "/login", Requests: requests, Status: 401}
}

// attack은 at의 창에 드는 로그를 name 파일에 쓴다.
func (b blockDir) attack(t *testing.T, name string, at time.Time, hops int, attackers ...accesslog.Attacker) {
	t.Helper()
	var buf bytes.Buffer
	to := at.Add(-30 * time.Second).Truncate(time.Minute)
	err := accesslog.Write(&buf, accesslog.Options{Seed: 1, From: to.Add(-5 * time.Minute), Window: 5 * time.Minute,
		Hops: hops, Normal: 5, Attackers: attackers})
	if err != nil {
		t.Fatal(err)
	}
	b.put(t, name, buf.String(), at)
}

// put은 파일의 수정 시각을 at으로 맞춘다. 명령이 오래된 파일을 건너뛴다.
func (b blockDir) put(t *testing.T, name, content string, at time.Time) {
	t.Helper()
	path := filepath.Join(b.logs(), name)
	writeFile(t, path, content)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func (b blockDir) documents(t *testing.T) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(b.proposals(), "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (b blockDir) open(t *testing.T) []alert.Occurrence {
	t.Helper()
	s, err := alert.Open(t.Context(), b.alerts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	all, err := s.Occurrences(t.Context(), time.Unix(0, 0), blockAt.AddDate(1, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(o alert.Occurrence) bool { return !o.ResolvedAt.IsZero() })
}

type blockJSON struct {
	Schema          string
	Records         int64
	Dropped         map[string]int64
	Clients         int
	ClientsOverflow int64 `json:"clients_overflow"`
	Targets         []struct {
		CIDR, Check, Alert string
		Requests, Errors   int64
	}
	Excluded []struct {
		CIDR, Reason string
	}
	OverLimit    int  `json:"over_limit"`
	CoolingDown  int  `json:"cooling_down"`
	Waiting      int  `json:"waiting"`
	DailyLimited bool `json:"daily_limited"`
	Rejected     int
	Proposal     *struct {
		ID     string
		Params proposal.BlockParams
	}
	Notices []struct {
		Subject string
	}
}

func blockRun(t *testing.T, at time.Time, want int, args []string) (blockJSON, result) {
	t.Helper()
	got := runAt(t, at, args...)
	if got.code != want {
		t.Fatalf("%+v", got)
	}
	var out blockJSON
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("%v: %+v", err, got)
	}
	return out, got
}

func (b blockJSON) cidr() string {
	if b.Proposal == nil {
		return ""
	}
	return b.Proposal.Params.CIDR
}

const (
	blockID1 = "d0d52513a52b790e04a58755e638bfac0f9c2d4f36e098cf09fb42a676a4041d"
	blockFP  = "583e29a3d9345f1002c85d8a667a762156f47dcacaf68ca662fecc40734c7ab3"
)

func TestProposeBlockSpanHasAction(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	out, _ := blockRun(t, blockAt, exitOK, b.args())
	want := proposal.BlockParams{CIDR: "203.0.113.7/32", TTL: 3600, Gateway: "local-envoy", Evidence: "alert:" + blockFP}
	if out.Schema != proposeBlockSchema || out.Proposal == nil || out.Proposal.Params != want || out.Proposal.ID != blockID1 ||
		len(out.Targets) != 1 || out.Targets[0].Requests != 200 || out.Targets[0].Errors != 200 ||
		out.Targets[0].Alert != "alert:"+blockFP || len(out.Notices) != 1 || len(out.Dropped) != 8 || out.Waiting != 0 {
		t.Fatalf("%+v", out)
	}
	if docs := b.documents(t); len(docs) != 1 || filepath.Base(docs[0]) != blockID1+".json" {
		t.Errorf("%v", docs)
	}
	s := oneSpan(t, b.spans())
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	version, _ := s["bot.rule_version"].(string)
	wantAttrs(t, s, map[string]any{"bot.execution_status": "success", "bot.task_key": "propose-block:2026-12-28T01:00:00Z",
		"bot.rule_id":            "block-abuse",
		"bot.proposed_action":    `{"action":"block_ip","target":"203.0.113.7/32","reason":"block-abuse@` + version + ` ` + blockFP + `"}`,
		"bot.ops_board.proposed": int64(1),
		"bot.ops_board.targets":  int64(1),
		"bot.ops_board.notices":  int64(1),
		"bot.ops_board.rejected": int64(0)})
	// 알림을 내보낸 것으로 남겨 다시 내지 않는다.
	out, _ = blockRun(t, blockAt, exitOK, b.args())
	if out.CoolingDown != 1 || out.Proposal != nil || len(out.Notices) != 0 || len(b.documents(t)) != 1 {
		t.Errorf("%+v", out)
	}
}

// 결과를 쓰지 못한 실행은 낸 제안이 없다. 판정한 대상 수는 남는다.
func TestProposeBlockWriteFailure(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	got := runAt(t, blockAt, b.args("--out", filepath.Join(b.dir, "no", "out.json"))...)
	if got.code != exitRecord || len(b.documents(t)) != 0 {
		t.Fatalf("%+v %v", got, b.documents(t))
	}
	wantAttrs(t, oneSpan(t, b.spans()), map[string]any{"bot.execution_status": "failure",
		"bot.ops_board.proposed": int64(0), "bot.ops_board.targets": int64(1), "bot.proposed_action": nil})
}

func TestProposeBlockSkipsAllowlist(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("192.0.2.10", 200))
	out, got := blockRun(t, blockAt, exitOK, b.args())
	if len(out.Targets) != 0 || len(out.Excluded) != 1 || out.Excluded[0].CIDR != "192.0.2.10/32" ||
		out.Excluded[0].Reason != "never_block" || out.Proposal != nil || len(out.Notices) != 0 {
		t.Fatalf("%+v", out)
	}
	if len(b.documents(t)) != 0 || len(b.open(t)) != 0 || strings.Contains(got.stderr, "trusted_hops") {
		t.Errorf("%v %+v %s", b.documents(t), b.open(t), got.stderr)
	}
	wantAttrs(t, oneSpan(t, b.spans()), map[string]any{"bot.ops_board.excluded": int64(1), "bot.proposed_action": nil})
}

func TestProposeBlockProtectedWarns(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("10.0.0.9", 200))
	out, got := blockRun(t, blockAt, exitOK, b.args())
	if len(out.Excluded) != 1 || out.Excluded[0].Reason != "protected" || len(b.documents(t)) != 0 ||
		!strings.Contains(got.stderr, "trusted_hops") {
		t.Errorf("%+v %s", out, got.stderr)
	}
}

func TestProposeBlockNoRecordsExits3(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	blockRun(t, blockAt, exitOK, b.args())
	later := blockAt.Add(time.Hour)
	out, _ := blockRun(t, later, exitUndecidable, b.args())
	if out.Records != 0 || out.Proposal != nil || len(b.open(t)) != 1 || len(b.documents(t)) != 1 {
		t.Errorf("%+v %+v", out, b.open(t))
	}
	all := spans(t, b.spans())
	if len(all) != 2 || all[1]["bot.execution_status"] != "undecidable" {
		t.Errorf("%+v", all)
	}
}

func TestProposeBlockAllDroppedExits3(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	blockRun(t, blockAt, exitOK, b.args())
	later := blockAt.Add(time.Hour)
	b.put(t, "a.jsonl", "not json\n", later)
	out, got := blockRun(t, later, exitUndecidable, b.args())
	if out.Dropped["malformed"] != 1 || len(b.open(t)) != 1 || !strings.Contains(got.stderr, "malformed 1") {
		t.Errorf("%+v %s", out, got.stderr)
	}
}

func TestProposeBlockForgedXFF(t *testing.T) {
	b := newBlockDir(t)
	a := attacker("203.0.113.7", 200)
	a.ForgedXFF = "198.51.100.200"
	b.attack(t, "a.jsonl", blockAt, 1, a)
	args := b.args(b.rule(t, "trusted_hops: 0", "trusted_hops: 1", "trusted_proxies: []", "trusted_proxies: [10.0.0.1/32]")...)
	out, got := blockRun(t, blockAt, exitOK, args)
	if out.cidr() != "203.0.113.7/32" || strings.Contains(got.stdout, "198.51.100.200") {
		t.Errorf("%+v", out)
	}
}

func TestProposeBlockOmitsLogStrings(t *testing.T) {
	b := newBlockDir(t)
	var lines strings.Builder
	for i := range 200 {
		at := blockAt.Add(-3 * time.Minute).Add(time.Duration(i) * time.Millisecond)
		fmt.Fprintf(&lines, `{"time":%q,"peer":"203.0.113.7","xff":"planted-xff","path":"/login/planted-path","status":401,"agent":"planted-agent"}`+"\n",
			at.Format(time.RFC3339Nano))
	}
	lines.WriteString(`{"time":"planted-time"}` + "\n" + `planted-garbage` + "\n" +
		fmt.Sprintf(`{"time":%q,"peer":"planted-peer","status":200}`+"\n", blockAt.Add(-3*time.Minute).Format(time.RFC3339)))
	b.put(t, "a.jsonl", lines.String(), blockAt)
	out, got := blockRun(t, blockAt, exitOK, b.args())
	if out.cidr() != "203.0.113.7/32" || out.Dropped["bad_time"] != 1 || out.Dropped["bad_address"] != 1 {
		t.Fatalf("%+v", out)
	}
	doc, err := os.ReadFile(b.documents(t)[0])
	if err != nil {
		t.Fatal(err)
	}
	span, err := os.ReadFile(b.spans())
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"stdout": got.stdout, "stderr": got.stderr, "document": string(doc), "span": string(span)} {
		if strings.Contains(s, "planted") {
			t.Errorf("%s에 로그 문자열: %s", name, s)
		}
	}
}

func TestProposeBlockAgainSameDay(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	first, _ := blockRun(t, blockAt, exitOK, b.args())
	later := blockAt.Add(3 * time.Hour)
	b.attack(t, "a.jsonl", later, 0, attacker("203.0.113.7", 200))
	second, _ := blockRun(t, later, exitOK, b.args())
	if first.Proposal == nil || second.Proposal == nil || first.Proposal.ID == second.Proposal.ID ||
		second.Proposal.ID != "d63a9fa264b57abd2fcd4082c4f62ef0f3f63f396560d781de4a1e00debb6e95" || len(b.documents(t)) != 2 {
		t.Errorf("%+v %+v", first.Proposal, second.Proposal)
	}
}

// 문서를 낸 뒤 기록에 실패하면 다음 실행이 같은 ID로 다시 낸다.
func TestProposeBlockRetrySameID(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	s, err := alert.Open(t.Context(), b.alerts())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		db, err := sql.Open("sqlite", b.alerts())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER fail_mark BEFORE INSERT ON block_proposal BEGIN SELECT RAISE(ABORT, 'no'); END")
	blockRun(t, blockAt, exitRecord, b.args())
	if len(b.documents(t)) != 1 {
		t.Fatalf("%v", b.documents(t))
	}
	exec("DROP TRIGGER fail_mark")
	out, _ := blockRun(t, blockAt.Add(time.Second), exitOK, b.args())
	if out.Proposal == nil || out.Proposal.ID != blockID1 || len(b.documents(t)) != 1 || len(out.Notices) != 1 {
		t.Errorf("%+v %v", out, b.documents(t))
	}
}

func TestProposeBlockSubmitFailure(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	_, got := blockRun(t, blockAt, exitRecord, b.args("--out-dir", filepath.Join(b.alerts(), "x")))
	wantAttrs(t, oneSpan(t, b.spans()), map[string]any{"bot.execution_status": "failure", "bot.ops_board.proposed": int64(0),
		"bot.ops_board.targets": int64(1), "bot.proposed_action": nil, "bot.output_ref": outputRef(got.stdout)})
	out, _ := blockRun(t, blockAt, exitOK, b.args())
	if out.CoolingDown != 0 || out.cidr() == "" || len(out.Notices) != 1 {
		t.Errorf("%+v", out)
	}
}

func TestProposeBlockCooldown(t *testing.T) {
	b := newBlockDir(t)
	at := blockAt
	run := func(offset time.Duration, ips ...string) blockJSON {
		t.Helper()
		at = blockAt.Add(offset)
		var all []accesslog.Attacker
		for i, ip := range ips {
			all = append(all, attacker(ip, 300-i))
		}
		b.attack(t, "a.jsonl", at, 0, all...)
		out, _ := blockRun(t, at, exitOK, b.args())
		return out
	}
	if out := run(0, "203.0.113.7", "203.0.113.8"); out.cidr() != "203.0.113.7/32" || out.Waiting != 1 {
		t.Fatalf("%+v", out)
	}
	// 앞 대상은 식지 않았고 남은 것을 낸다.
	if out := run(time.Minute, "203.0.113.7", "203.0.113.8"); out.cidr() != "203.0.113.8/32" || out.CoolingDown != 1 || out.Waiting != 0 {
		t.Errorf("%+v", out)
	}
	if out := run(2*time.Hour-time.Second, "203.0.113.7"); out.Proposal != nil || out.CoolingDown != 1 {
		t.Errorf("%+v", out)
	}
	if out := run(2*time.Hour, "203.0.113.7"); out.cidr() != "203.0.113.7/32" || out.CoolingDown != 0 {
		t.Errorf("%+v", out)
	}
}

// 다른 게이트웨이의 제안은 식히지 않고, 넓은 대역의 앞 제안은 그 안의 주소를 식힌다.
func TestProposeBlockCooldownOverlap(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	wide := b.rule(t, "ipv4_prefix: 32", "ipv4_prefix: 24")
	if out, _ := blockRun(t, blockAt, exitOK, b.args(wide...)); out.cidr() != "203.0.113.0/24" {
		t.Fatalf("%+v", out)
	}
	if out, _ := blockRun(t, blockAt, exitOK, b.args()); out.Proposal != nil || out.CoolingDown != 1 {
		t.Errorf("%+v", out)
	}
	other := b.rule(t, "gateway: local-envoy", "gateway: other")
	if out, _ := blockRun(t, blockAt, exitOK, b.args(other...)); out.cidr() != "203.0.113.7/32" {
		t.Errorf("%+v", out)
	}
}

func TestProposeBlockDailyLimit(t *testing.T) {
	b := newBlockDir(t)
	limit := b.rule(t, "max_per_day: 20", "max_per_day: 1")
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200), attacker("203.0.113.8", 150))
	if out, _ := blockRun(t, blockAt, exitOK, b.args(limit...)); out.cidr() == "" || out.DailyLimited {
		t.Fatalf("%+v", out)
	}
	out, _ := blockRun(t, blockAt, exitOK, b.args(limit...))
	if out.Proposal != nil || !out.DailyLimited || out.Waiting != 1 || out.CoolingDown != 1 {
		t.Errorf("%+v", out)
	}
	later := blockAt.Add(24 * time.Hour)
	b.attack(t, "a.jsonl", later, 0, attacker("203.0.113.8", 150))
	if out, _ := blockRun(t, later, exitOK, b.args(limit...)); out.cidr() != "203.0.113.8/32" || out.DailyLimited {
		t.Errorf("%+v", out)
	}
}

func TestProposeBlockTargetLimit(t *testing.T) {
	b := newBlockDir(t)
	one := b.rule(t, "max_targets: 20", "max_targets: 1")
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200), attacker("203.0.113.8", 150),
		attacker("192.0.2.1", 200), attacker("192.0.2.2", 200))
	out, _ := blockRun(t, blockAt, exitOK, b.args(one...))
	if len(out.Targets) != 1 || out.OverLimit != 1 || len(out.Excluded) != 1 || len(out.Notices) != 1 || len(b.open(t)) != 1 {
		t.Fatalf("%+v", out)
	}
	wantAttrs(t, oneSpan(t, b.spans()), map[string]any{"bot.ops_board.excluded": int64(2), "bot.ops_board.over_limit": int64(1)})
	// 순위가 바뀌어 상한을 넘은 대상의 열린 알림은 닫지 않는다.
	later := blockAt.Add(time.Minute)
	b.attack(t, "a.jsonl", later, 0, attacker("203.0.113.7", 200), attacker("203.0.113.8", 250))
	blockRun(t, later, exitOK, b.args(one...))
	if got := b.open(t); len(got) != 2 {
		t.Errorf("%+v", got)
	}
}

func TestProposeBlockResolvesAlert(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	blockRun(t, blockAt, exitOK, b.args())
	// 다른 규칙의 열린 알림은 닫지 않는다.
	s, err := alert.Open(t.Context(), b.alerts())
	if err != nil {
		t.Fatal(err)
	}
	err = s.Observe(t.Context(), []alert.Signal{{RuleID: "other", Subject: "x", State: alert.Firing, Severity: alert.Ticket}}, blockAt)
	if closeErr := s.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	later := blockAt.Add(10 * time.Minute)
	b.attack(t, "a.jsonl", later, 0)
	blockRun(t, later, exitOK, b.args())
	if got := b.open(t); len(got) != 1 || got[0].RuleID != "other" {
		t.Errorf("%+v", got)
	}
}

func TestProposeBlockReadsFileModifiedAtFrom(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	from := time.Date(2026, 12, 28, 0, 55, 0, 0, time.UTC)
	chtimes := func(at time.Time) {
		if err := os.Chtimes(filepath.Join(b.logs(), "a.jsonl"), at, at); err != nil {
			t.Fatal(err)
		}
	}
	chtimes(from.Add(-time.Second))
	blockRun(t, blockAt, exitUndecidable, b.args())
	chtimes(from)
	if out, _ := blockRun(t, blockAt, exitOK, b.args()); out.cidr() == "" {
		t.Errorf("%+v", out)
	}
}

// 규칙 파일 검사를 지나지 않은 값이라도 만료 없는 제안은 내지 않는다.
func TestProposeBlockRejected(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200), attacker("203.0.113.8", 150))
	rule, err := loadBlockRule(blockRuleFile)
	if err != nil {
		t.Fatal(err)
	}
	rule.TTL = 0
	o := proposeBlockOptions{logs: b.logs(), alertsDB: b.alerts(), outDir: b.proposals()}
	var stderr bytes.Buffer
	res, err := runProposeBlock(t.Context(), o, rule, blockAt, &stderr)
	if err != nil || res.code != exitFail || res.proposed != nil || res.counts["rejected"] != 1 || res.counts["proposed"] != 0 ||
		!strings.Contains(stderr.String(), "ttl") || !strings.Contains(string(res.body), `"proposal":null`) {
		t.Fatalf("%+v %v %s", res, err, stderr.String())
	}
	if err := res.after(t.Context()); err != nil || len(b.documents(t)) != 0 {
		t.Errorf("%v %v", err, b.documents(t))
	}
}

func TestProposeBlockRejectsCustomerScope(t *testing.T) {
	b := newBlockDir(t)
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	got := runAt(t, blockAt, b.args("--data-scope", "customer")...)
	if got.code != exitUsage || got.stdout != "" || !strings.Contains(got.stderr, "고객 데이터") ||
		len(b.documents(t)) != 0 || len(spans(t, b.spans())) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestProposeBlockUsageAndFailures(t *testing.T) {
	b := newBlockDir(t)
	for name, args := range map[string][]string{
		"no_logs":     b.args("--logs", ""),
		"extra":       b.args("extra"),
		"bad_rule":    b.args(b.rule(t, "window: 5m", "window: 1h")...),
		"no_rule":     b.args("--rules", filepath.Join(b.dir, "no.yaml")),
		"bad_trigger": b.args("--trigger", "x"),
	} {
		if got := runAt(t, blockAt, args...); got.code != exitUsage || got.stdout != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if len(spans(t, b.spans())) != 0 {
		t.Error("span을 남김")
	}
	got := runAt(t, blockAt, b.args("--logs", filepath.Join(b.dir, "no"))...)
	if got.code != exitFail || got.stdout != "" || !strings.Contains(got.stderr, "--logs") {
		t.Errorf("%+v", got)
	}
	if _, err := os.Stat(b.alerts()); !os.IsNotExist(err) {
		t.Errorf("알림 저장소를 만듦: %v", err)
	}
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	got = runAt(t, blockAt, b.args("--spans-out", filepath.Join(b.dir, "access", "a.jsonl", "x"))...)
	if got.code != exitRecord || got.stdout != "" || len(b.documents(t)) != 0 {
		t.Errorf("%+v", got)
	}
}

// 대상 이름이 같은 다른 규칙의 알림을 제안의 근거로 쓰지 않는다.
func TestProposeBlockEvidenceIgnoresOtherRule(t *testing.T) {
	b := newBlockDir(t)
	s, err := alert.Open(t.Context(), b.alerts())
	if err != nil {
		t.Fatal(err)
	}
	// 차단 알림보다 늦게 열려 발생 목록에서 뒤에 온다.
	signal := alert.Signal{RuleID: "other", Subject: "203.0.113.7/32", State: alert.Firing, Severity: alert.Ticket}
	block := alert.Signal{RuleID: "block-abuse", Subject: "203.0.113.7/32", State: alert.Firing, Severity: alert.Ticket}
	err = s.Observe(t.Context(), []alert.Signal{block}, blockAt.Add(-time.Minute))
	if err == nil {
		err = s.Observe(t.Context(), []alert.Signal{signal}, blockAt)
	}
	if closeErr := s.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	b.attack(t, "a.jsonl", blockAt, 0, attacker("203.0.113.7", 200))
	out, _ := blockRun(t, blockAt, exitOK, b.args())
	if out.Proposal == nil || out.Proposal.Params.Evidence != "alert:"+blockFP {
		t.Errorf("%+v", out.Proposal)
	}
	if got := b.open(t); len(got) != 2 {
		t.Errorf("%+v", got)
	}
}
