// Package runrecord는 opsboard 실행 한 번을 bot-record의 record.Span으로 만들어 JSON Lines 파일에 남긴다.
package runrecord

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bot-loop/bot-record/record"
)

// botID는 ontology create_issue의 제안자 목록과 같은 이름이다.
const botID = "ops-board"

// 이 저장소만 쓰는 속성. 수는 attrPrefix 뒤에 Counts의 키를 붙인다.
const (
	attrPrefix              = "bot.ops_board."
	attrCommand             = attrPrefix + "command"
	attrFingerprints        = attrPrefix + "fingerprints"
	attrFingerprintsOmitted = attrPrefix + "fingerprints_omitted"
)

const maxFingerprints = 50

// 명령마다 success와 undecidable에 있어야 하는 Counts의 키. 그 밖의 키는 오류다.
var countKeys = map[string][]string{
	"block-report": {"proposed", "missing", "approved", "unapproved", "apply_failed", "readback_failed",
		"readback_unknown", "wrong_blocks", "overdue"},
	"burn":          {"slos", "page", "ticket", "stopped", "low_traffic", "no_data", "notices", "muted"},
	"candidates":    {"candidates", "new", "returned", "suppressed", "issued", "resolved", "undecided", "stopped", "evidence_missing"},
	"cache-cost":    {"prefixes", "unmapped", "evidence_missing"},
	"card":          {"items_ok", "items_empty", "items_failed", "items_not_configured"},
	"collect":       {"files", "documents", "duplicate_documents", "spans", "accepted", "rejected", "export_rows", "empty_windows"},
	"collect-check": {"problems", "runs", "received", "notices"},
	"log-errors":    {"records", "errors", "templates", "alerted", "known", "new", "returned", "over_limit", "unparsed"},
	"propose-block": {"records", "dropped", "clients", "targets", "excluded", "over_limit", "cooling_down", "waiting",
		"proposed", "rejected", "notices"},
	"propose-issue": {"proposed"},
	"propose-mute":  {"alerts", "eligible", "proposed", "cooling_down", "over_limit", "rejected"},
	"report":        {"new", "returned", "converted", "deltas", "pending", "notices", "scores"},
}

// Run은 실행 한 번의 사실이다.
type Run struct {
	BotVersion, Trigger, DataScope string
	Command                        string // block-report, burn, card, candidates, cache-cost, collect, collect-check, log-errors, propose-block, propose-issue, propose-mute, report
	TaskKey                        string
	Status                         string // success, failure, timeout, undecidable
	RuleID, RuleVersion            string // 규칙을 쓰지 않는 collect는 비움
	OutputRef                      string // sha256:<결과 JSON의 해시>. 결과가 없으면 비움
	Latency                        time.Duration
	Counts                         map[string]int64
	Fingerprints                   []string               // 이번에 새로 나왔거나 되돌아온 open 후보
	Proposed                       *record.ProposedAction // 이번에 낸 제안. 실행 권한은 없다
	OnBehalfOf                     string                 // 제안을 요청한 person:<id>. 없으면 비움
}

// Check는 실행 전에 알 수 있는 값을 검사한다.
func Check(r Run) error {
	s := core(r)
	// task_key와 상태는 실행해야 정해지므로 자리만 채운다.
	s[record.TaskKey], s[record.ExecutionStatus] = "check", "success"
	return s.Validate(nil)
}

// Own은 이 저장소가 채우는 전용 속성만 돌려준다. 런타임 워커에서 쓴다.
// 필수 속성은 런타임이 채우므로 자리만 채워 Validate한다. Status는 돌려주지 않지만 필수 수를 정하므로 채워야 한다.
// 런타임은 처리기가 상태를 남기지 않은 성공을 success로 적는다. undecidable이면 처리기가 bot.execution_status도 남겨야 한다.
// Latency가 0이면 bot.latency_ms를 빼서 런타임이 잰 시간이 남게 한다.
func Own(r Run) (record.Span, error) {
	s, ownErr := own(r)
	if r.Latency == 0 {
		delete(s, record.LatencyMs)
	}
	full := core(Run{BotVersion: "own", Trigger: "schedule", DataScope: "internal"})
	full[record.TaskKey], full[record.ExecutionStatus] = "own", r.Status
	maps.Copy(full, s)
	if err := errors.Join(ownErr, full.Validate(nil)); err != nil {
		return nil, err
	}
	return s, nil
}

// Span은 Own에 필수 속성 여섯 개를 더해 Validate까지 통과한 값만 돌려준다.
func Span(r Run) (record.Span, error) {
	s, ownErr := own(r)
	maps.Copy(s, core(r))
	s[record.TaskKey], s[record.ExecutionStatus] = r.TaskKey, r.Status
	if err := errors.Join(ownErr, s.Validate(nil)); err != nil {
		return nil, err
	}
	return s, nil
}

// core는 필수 속성 가운데 실행 전에 정해지는 것이다.
func core(r Run) record.Span {
	return record.Span{
		record.BotID:      botID,
		record.BotVersion: r.BotVersion,
		record.Trigger:    r.Trigger,
		record.DataScope:  r.DataScope,
	}
}

// own은 오류가 있어도 만든 속성을 돌려준다. Span이 Validate의 오류와 함께 모으기 위해서다.
func own(r Run) (record.Span, error) {
	var errs []error
	keys, ok := countKeys[r.Command]
	if !ok {
		errs = append(errs, fmt.Errorf("모르는 명령: %q", r.Command))
	}
	if r.Command != "collect" && (r.RuleID == "" || r.RuleVersion == "") {
		errs = append(errs, fmt.Errorf("%s와 %s 필요", record.RuleID, record.RuleVersion))
	}
	if r.Status == "success" || r.Status == "undecidable" {
		for _, k := range keys {
			if _, ok := r.Counts[k]; !ok {
				errs = append(errs, fmt.Errorf("필수 수 없음: %s", k))
			}
		}
	}

	s := record.Span{attrCommand: r.Command, record.LatencyMs: r.Latency.Milliseconds()}
	for _, k := range slices.Sorted(maps.Keys(r.Counts)) {
		if !slices.Contains(keys, k) {
			errs = append(errs, fmt.Errorf("모르는 수: %s", k))
			continue
		}
		s[attrPrefix+k] = r.Counts[k]
	}
	var proposed string
	if r.Proposed != nil {
		b, err := json.Marshal(r.Proposed)
		if err == nil {
			_, err = record.ParseAction(string(b))
		}
		errs = append(errs, err)
		proposed = string(b)
	}
	for k, v := range map[string]string{
		record.ProposedActionKey: proposed,
		record.OnBehalfOf:        r.OnBehalfOf,
		record.RuleID:            r.RuleID,
		record.RuleVersion:       r.RuleVersion,
		record.OutputRef:         r.OutputRef,
	} {
		if v != "" {
			s[k] = v
		}
	}
	if n := len(r.Fingerprints); n > 0 {
		s[attrFingerprints] = strings.Join(r.Fingerprints[:min(n, maxFingerprints)], ",")
		if n > maxFingerprints {
			s[attrFingerprintsOmitted] = int64(n - maxFingerprints)
		}
	}
	return s, errors.Join(errs...)
}

// Open은 실행 기록 파일을 붙이기용으로 연다. 폴더가 없으면 만든다.
func Open(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
}

// Append는 s를 w에 JSON 한 줄로 붙인다.
func Append(w io.Writer, s record.Span) error {
	line, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = w.Write(append(line, '\n'))
	return err
}
