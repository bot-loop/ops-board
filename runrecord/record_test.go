package runrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/bot-record/record"
)

func valid() Run {
	return Run{
		BotVersion: "0.1.0", Trigger: "schedule", DataScope: "internal",
		Command: "cache-cost", TaskKey: "cache-cost:a/b", Status: "success",
		RuleID: "slow", RuleVersion: "sha256:1", OutputRef: "sha256:2",
		Latency: 1500 * time.Millisecond,
		Counts:  map[string]int64{"prefixes": 2, "unmapped": 1, "evidence_missing": 0},
	}
}

func TestSpanAttributes(t *testing.T) {
	got, err := Span(valid())
	if err != nil {
		t.Fatal(err)
	}
	want := record.Span{
		"bot.id": "ops-board", "bot.version": "0.1.0", "bot.trigger": "schedule", "bot.data_scope": "internal",
		"bot.task_key": "cache-cost:a/b", "bot.execution_status": "success",
		"bot.rule_id": "slow", "bot.rule_version": "sha256:1", "bot.output_ref": "sha256:2", "bot.latency_ms": int64(1500),
		"bot.ops_board.command": "cache-cost", "bot.ops_board.prefixes": int64(2),
		"bot.ops_board.unmapped": int64(1), "bot.ops_board.evidence_missing": int64(0),
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestSpanInvalid(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Run)
		msg    string
	}{
		"bad_trigger":     {func(r *Run) { r.Trigger = "cron" }, "bot.trigger"},
		"bad_data_scope":  {func(r *Run) { r.DataScope = "public" }, "bot.data_scope"},
		"no_bot_version":  {func(r *Run) { r.BotVersion = "" }, "bot.version"},
		"no_task_key":     {func(r *Run) { r.TaskKey = "" }, "bot.task_key"},
		"bad_status":      {func(r *Run) { r.Status = "ok" }, "bot.execution_status"},
		"no_rule_id":      {func(r *Run) { r.RuleID = "" }, "bot.rule_id"},
		"no_rule_version": {func(r *Run) { r.RuleVersion = "" }, "bot.rule_version"},
		"missing_count":   {func(r *Run) { delete(r.Counts, "unmapped") }, "unmapped"},
		"unknown_count":   {func(r *Run) { r.Counts["routes"] = 1 }, "routes"},
		"unknown_command": {func(r *Run) { r.Command, r.Counts = "state", nil }, "모르는 명령"},
	} {
		t.Run(name, func(t *testing.T) {
			r := valid()
			c.change(&r)
			s, err := Span(r)
			if s != nil || err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("s = %v, err = %v", s, err)
			}
		})
	}
}

// 실패한 실행은 수가 없어도 남고, collect는 규칙이 없어도 남는다.
func TestSpanOptional(t *testing.T) {
	r := valid()
	r.Status, r.Counts, r.OutputRef = "failure", nil, ""
	s, err := Span(r)
	if _, ok := s["bot.output_ref"]; err != nil || ok {
		t.Fatalf("s = %v, err = %v", s, err)
	}
	r = valid()
	r.Command, r.RuleID, r.RuleVersion = "collect", "", ""
	r.Counts = map[string]int64{}
	for _, k := range countKeys["collect"] {
		r.Counts[k] = 0
	}
	s, err = Span(r)
	if _, ok := s["bot.rule_id"]; err != nil || ok {
		t.Fatalf("s = %v, err = %v", s, err)
	}
}

func TestCheck(t *testing.T) {
	r := Run{BotVersion: "0.1.0", Trigger: "human", DataScope: "customer"}
	if err := Check(r); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Run){
		"bad_trigger":    func(r *Run) { r.Trigger = "cron" },
		"bad_data_scope": func(r *Run) { r.DataScope = "" },
		"no_bot_version": func(r *Run) { r.BotVersion = "" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := r
			change(&bad)
			if Check(bad) == nil {
				t.Fatal("오류 없음")
			}
		})
	}
}

func TestOwnHasNoCoreAttributes(t *testing.T) {
	s, err := Own(valid())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{record.BotID, record.BotVersion, record.Trigger, record.TaskKey, record.ExecutionStatus, record.DataScope} {
		if v, ok := s[k]; ok {
			t.Errorf("%s = %v", k, v)
		}
	}
	if s["bot.ops_board.command"] != "cache-cost" || s["bot.rule_id"] != "slow" {
		t.Errorf("s = %v", s)
	}
	r := valid()
	r.RuleID = ""
	if s, err := Own(r); err == nil || s != nil {
		t.Errorf("s = %v, err = %v", s, err)
	}
}

// 런타임은 Own의 값을 Validate하기 전에 상태를 success로 채운다. 잘못된 상태로 빠진 수는 여기서만 잡힌다.
func TestOwnInvalid(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Run)
		msg    string
	}{
		"no_status":        {func(r *Run) { r.Status, r.Counts = "", nil }, "bot.execution_status"},
		"bad_status":       {func(r *Run) { r.Status, r.Counts = "ok", nil }, "bot.execution_status"},
		"negative_latency": {func(r *Run) { r.Latency = -time.Second }, "bot.latency_ms"},
		"missing_count":    {func(r *Run) { delete(r.Counts, "unmapped") }, "unmapped"},
		"no_rule_version":  {func(r *Run) { r.RuleVersion = "" }, "bot.rule_version"},
	} {
		t.Run(name, func(t *testing.T) {
			r := valid()
			c.change(&r)
			s, err := Own(r)
			if s != nil || err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("s = %v, err = %v", s, err)
			}
		})
	}
}

// 런타임은 bot.latency_ms가 없을 때만 워크플로의 실행 시간을 채운다.
func TestOwnLatency(t *testing.T) {
	for _, c := range []struct {
		latency time.Duration
		want    any
	}{{0, nil}, {1500 * time.Millisecond, int64(1500)}} {
		r := valid()
		r.Latency = c.latency
		s, err := Own(r)
		if err != nil || s["bot.latency_ms"] != c.want {
			t.Errorf("%v: s = %v, err = %v", c.latency, s, err)
		}
	}
}

// 런타임 워커처럼 Own의 값을 record.Run의 JSON으로 넘겨 읽고 필수 속성을 더하면 Validate를 통과한다.
func TestOwnThroughRuntime(t *testing.T) {
	for command, keys := range countKeys {
		t.Run(command, func(t *testing.T) {
			r := Run{Command: command, Status: "success", RuleID: "slow", RuleVersion: "sha256:1", OutputRef: "sha256:2",
				Counts: map[string]int64{}, Fingerprints: []string{"a", "b"}}
			for i, k := range keys {
				r.Counts[k] = int64(i)
			}
			own, err := Own(r)
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(record.Run{Attrs: own})
			if err != nil {
				t.Fatal(err)
			}
			got, err := record.DecodeRun(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got.Attrs, own) {
				t.Errorf("got %v, want %v", got.Attrs, own)
			}
			maps.Copy(got.Attrs, record.Span{
				"bot.id": "ops-board", "bot.version": "0123456789abcdef", "bot.trigger": "schedule",
				"bot.task_key": "ops-board:schedule:1", "bot.execution_status": "success", "bot.data_scope": "internal",
			})
			if err := got.Attrs.Validate(nil); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestSpanFingerprintLimit(t *testing.T) {
	var list []string
	for i := range 53 {
		list = append(list, strconv.Itoa(i))
	}
	for _, c := range []struct {
		n       int
		omitted any
	}{{50, nil}, {53, int64(3)}} {
		r := valid()
		r.Fingerprints = list[:c.n]
		s, err := Span(r)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := s["bot.ops_board.fingerprints"].(string)
		if !slices.Equal(strings.Split(got, ","), list[:50]) || s["bot.ops_board.fingerprints_omitted"] != c.omitted {
			t.Errorf("n = %d: %v", c.n, s)
		}
	}
}

func TestOpenAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out", "spans.jsonl")
	for _, id := range []string{"a", "b"} {
		f, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(Append(f, record.Span{"bot.id": id}), f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, []byte(`{"bot.id":"a"}`+"\n"+`{"bot.id":"b"}`+"\n")) {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := Open(filepath.Join(path, "x")); err == nil {
		t.Error("파일 아래 경로를 엶")
	}
}

func TestSpanCollectCheck(t *testing.T) {
	r := valid()
	r.Command, r.TaskKey, r.Status = "collect-check", "collect-check:t", "success"
	r.Counts = map[string]int64{"problems": 0, "runs": 1, "received": 2, "notices": 0}
	if s, err := Span(r); err != nil || s["bot.ops_board.received"] != int64(2) {
		t.Fatalf("s = %v, err = %v", s, err)
	}
	delete(r.Counts, "notices")
	if _, err := Span(r); err == nil || !strings.Contains(err.Error(), "notices") {
		t.Fatal(err)
	}
}

func TestSpanBurn(t *testing.T) {
	r := valid()
	r.Command, r.TaskKey = "burn", "burn:t"
	r.Counts = map[string]int64{"slos": 2, "page": 1, "ticket": 0, "stopped": 0, "low_traffic": 0, "no_data": 1, "notices": 1, "muted": 0}
	s, err := Span(r)
	if err != nil {
		t.Fatal(err)
	}
	if s["bot.ops_board.no_data"] != int64(1) || s["bot.ops_board.command"] != "burn" {
		t.Errorf("%v", s)
	}
	delete(r.Counts, "muted")
	if _, err := Span(r); err == nil {
		t.Error("muted 없이 통과")
	}
}

func TestSpanCard(t *testing.T) {
	r := valid()
	r.Command, r.TaskKey = "card", "card:f"
	r.Counts = map[string]int64{"items_ok": 2, "items_empty": 1, "items_failed": 1, "items_not_configured": 1}
	if s, err := Span(r); err != nil || s["bot.ops_board.items_failed"] != int64(1) {
		t.Fatalf("s = %v, err = %v", s, err)
	}
	delete(r.Counts, "items_empty")
	if _, err := Span(r); err == nil || !strings.Contains(err.Error(), "items_empty") {
		t.Fatal(err)
	}
}

func TestSpanProposeMute(t *testing.T) {
	r := valid()
	r.Command, r.TaskKey = "propose-mute", "propose-mute:t"
	r.Counts = map[string]int64{"alerts": 2, "eligible": 1, "proposed": 1, "cooling_down": 0, "over_limit": 0, "rejected": 0}
	r.Proposed = &record.ProposedAction{Action: "mute_alert", Target: "alert:f", Reason: "mute-noisy@v f"}
	r.OnBehalfOf = "person:a"
	s, err := Span(r)
	if err != nil {
		t.Fatal(err)
	}
	if s["bot.proposed_action"] != `{"action":"mute_alert","target":"alert:f","reason":"mute-noisy@v f"}` ||
		s["bot.on_behalf_of"] != "person:a" || s["bot.ops_board.proposed"] != int64(1) {
		t.Errorf("%v", s)
	}
	r.Proposed.Reason = ""
	if _, err := Span(r); err == nil {
		t.Error("이유 없는 제안 통과")
	}
	r.Proposed, r.OnBehalfOf = nil, ""
	delete(r.Counts, "rejected")
	if _, err := Span(r); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatal(err)
	}
}

func TestSpanProposeIssue(t *testing.T) {
	r := valid()
	r.Command, r.TaskKey = "propose-issue", "propose-issue:f"
	r.Counts = map[string]int64{"proposed": 1}
	r.Proposed = &record.ProposedAction{Action: "create_issue", Target: "o/r", Reason: "issue-targets@v f"}
	s, err := Span(r)
	if err != nil {
		t.Fatal(err)
	}
	if s["bot.proposed_action"] != `{"action":"create_issue","target":"o/r","reason":"issue-targets@v f"}` ||
		s["bot.ops_board.proposed"] != int64(1) {
		t.Errorf("%v", s)
	}
	r.Counts = map[string]int64{}
	if _, err := Span(r); err == nil || !strings.Contains(err.Error(), "proposed") {
		t.Fatal(err)
	}
}

func TestSpanLogErrorsCounts(t *testing.T) {
	counts := map[string]int64{}
	for _, k := range []string{"records", "errors", "templates", "alerted", "known", "new", "returned", "over_limit", "unparsed"} {
		counts[k] = 1
	}
	r := Run{BotVersion: "v", Trigger: "schedule", DataScope: "internal", Command: "log-errors", TaskKey: "log-errors:2026-W51",
		Status: "success", RuleID: "silent-error", RuleVersion: "v", Counts: counts}
	if s, err := Span(r); err != nil || s["bot.ops_board.over_limit"] != int64(1) {
		t.Fatal(s, err)
	}
	delete(counts, "unparsed")
	if _, err := Span(r); err == nil {
		t.Fatal("unparsed 없이 통과")
	}
}

func TestSpanProposeBlock(t *testing.T) {
	r := valid()
	r.Command, r.TaskKey = "propose-block", "propose-block:t"
	r.Counts = map[string]int64{}
	for _, k := range []string{"records", "dropped", "clients", "targets", "excluded", "over_limit", "cooling_down", "waiting",
		"proposed", "rejected", "notices"} {
		r.Counts[k] = 1
	}
	r.Proposed = &record.ProposedAction{Action: "block_ip", Target: "203.0.113.7/32", Reason: "block-abuse@v f"}
	s, err := Span(r)
	if err != nil {
		t.Fatal(err)
	}
	if s["bot.proposed_action"] != `{"action":"block_ip","target":"203.0.113.7/32","reason":"block-abuse@v f"}` ||
		s["bot.ops_board.waiting"] != int64(1) {
		t.Errorf("%v", s)
	}
	delete(r.Counts, "dropped")
	if _, err := Span(r); err == nil || !strings.Contains(err.Error(), "dropped") {
		t.Fatal(err)
	}
}

func TestSpanBlockReport(t *testing.T) {
	r := valid()
	r.Command, r.TaskKey = "block-report", "block-report:2026-W53"
	r.Counts = map[string]int64{"proposed": 1, "missing": 0, "approved": 1, "unapproved": 0, "apply_failed": 0,
		"readback_failed": 0, "readback_unknown": 0, "wrong_blocks": 0, "overdue": 1}
	s, err := Span(r)
	if err != nil || s["bot.ops_board.overdue"] != int64(1) {
		t.Fatalf("s = %v, err = %v", s, err)
	}
	delete(r.Counts, "readback_unknown")
	if _, err := Span(r); err == nil {
		t.Fatal("수가 빠졌는데 통과")
	}
}
