// Package blockreport는 낸 차단 제안과 차단 기록 파일로 주간 차단 보고를 계산한다. 저장소를 열지 않는다.
// 계약은 docs/design/v0.3.md의 #17 절에 있다.
package blockreport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"slices"
	"time"
)

const (
	recordsSchema = "ops-board.block_records.v1"
	maxRecords    = 16 << 20
)

// 실행 결과다.
const (
	resultApplied = "applied"
	resultFailed  = "failed"
)

var (
	// ErrBadRecords는 형식, 시각, 게이트웨이가 맞지 않는 차단 기록 파일이다.
	ErrBadRecords = errors.New("blockreport: 쓸 수 없는 차단 기록 파일")

	proposalID = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// gatewayName은 rules.GatewayName과 같은 형식이다. 이 패키지는 rules를 import하지 않는다.
	gatewayName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Records는 ops-board.block_records.v1 파일이다. Load로만 만든다.
type Records struct {
	AsOf      time.Time
	Proposals []Proposal
	Gateways  []Gateway
}

// Proposal은 제출한 제안 하나의 승인, 실행, 해제 기록이다.
type Proposal struct {
	ID           string
	SubmittedAt  time.Time
	ApprovedAt   []time.Time // 이른 순
	Execution    *Execution  // 실행하지 않았으면 nil
	WrongBlockAt *time.Time  // 오차단으로 해제한 시각. 없으면 nil
}

// Execution은 실행 한 번이다.
type Execution struct {
	StartedAt  time.Time
	Result     string
	ReadbackOK *bool // 다시 읽어 확인하지 않았으면 nil
}

// Gateway는 ObservedAt에 게이트웨이에서 읽은 관리 규칙 전부다.
type Gateway struct {
	Name       string
	ObservedAt time.Time
	Rules      []Rule
}

// Rule은 게이트웨이의 차단 규칙 하나다.
type Rule struct {
	CIDR      netip.Prefix
	ExpiresAt *time.Time // 만료가 없으면 nil
}

// Load는 차단 기록 파일을 읽는다. 중복 키, 모르는 필드, 빠진 필드, 범위 밖 값, 16MiB를 넘는 파일은 ErrBadRecords다.
func Load(r io.Reader) (Records, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxRecords+1))
	if err != nil {
		return Records{}, fmt.Errorf("blockreport: 차단 기록 파일 읽기: %w", err)
	}
	if len(data) > maxRecords {
		return Records{}, fmt.Errorf("%w: %d바이트를 넘음", ErrBadRecords, maxRecords)
	}
	out, err := parseRecords(data)
	if err != nil {
		return Records{}, fmt.Errorf("%w: %w", ErrBadRecords, err)
	}
	return out, nil
}

// object는 keys 밖의 키와 중복 키가 없는 JSON 객체를 읽는다. 대소문자가 다른 키는 모르는 필드다.
// 빠진 키는 값을 읽을 때 nullable이 거부한다.
func object(data []byte, keys ...string) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	for k := range m {
		if !slices.Contains(keys, k) {
			return nil, errors.New("모르는 필드가 있음")
		}
	}
	return m, uniqueKeys(data)
}

// uniqueKeys는 객체 하나에 같은 키가 두 번 있으면 오류다. encoding/json은 마지막 값만 남긴다.
// data는 객체나 null로 읽힌 JSON이어야 한다.
func uniqueKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return err
	}
	seen := map[json.Token]bool{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		if seen[key] {
			return fmt.Errorf("키 %s가 중복", key)
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
	}
	return nil
}

// nullable은 null이면 nil을 돌려준다. 빠진 필드는 null로 읽지 않는다.
func nullable[T any](m map[string]json.RawMessage, key string) (*T, error) {
	raw, ok := m[key]
	if !ok {
		return nil, fmt.Errorf("필드 %s가 없음", key)
	}
	var v *T
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return v, nil
}

// value는 null을 거부한다.
func value[T any](m map[string]json.RawMessage, key string) (T, error) {
	v, err := nullable[T](m, key)
	if err == nil && v == nil {
		err = fmt.Errorf("%s가 null", key)
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return *v, nil
}

// list는 key의 배열을 항목마다 parse로 읽는다. null은 거부한다.
func list[T any](m map[string]json.RawMessage, key string, parse func([]byte) (T, error)) ([]T, error) {
	raw, err := value[[]json.RawMessage](m, key)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(raw))
	for i, item := range raw {
		v, err := parse(item)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", key, i, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func parseRecords(data []byte) (out Records, err error) {
	m, err := object(data, "schema", "as_of", "proposals", "gateways")
	if err != nil {
		return out, err
	}
	schema, err := value[string](m, "schema")
	if err != nil {
		return out, err
	}
	if schema != recordsSchema {
		return out, fmt.Errorf("schema %q", schema)
	}
	if out.AsOf, err = value[time.Time](m, "as_of"); err != nil {
		return out, err
	}
	if out.Proposals, err = list(m, "proposals", parseProposal); err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, p := range out.Proposals {
		if seen[p.ID] {
			return out, fmt.Errorf("proposals의 id %s가 중복", p.ID)
		}
		seen[p.ID] = true
	}
	if out.Gateways, err = list(m, "gateways", parseGateway); err != nil {
		return out, err
	}
	// 같은 게이트웨이가 두 번 있으면 만료 지난 규칙을 두 번 센다.
	names := map[string]bool{}
	for _, g := range out.Gateways {
		if names[g.Name] {
			return out, fmt.Errorf("gateways의 name %s가 중복", g.Name)
		}
		names[g.Name] = true
	}
	return out, nil
}

func parseProposal(data []byte) (p Proposal, err error) {
	m, err := object(data, "id", "submitted_at", "approved_at", "execution", "wrong_block_at")
	if err != nil {
		return p, err
	}
	if p.ID, err = value[string](m, "id"); err != nil {
		return p, err
	}
	if !proposalID.MatchString(p.ID) {
		return p, errors.New("id는 64자리 소문자 16진수")
	}
	if p.SubmittedAt, err = value[time.Time](m, "submitted_at"); err != nil {
		return p, err
	}
	approved, err := value[[]*time.Time](m, "approved_at")
	if err != nil {
		return p, err
	}
	for _, at := range approved {
		if at == nil || at.Before(p.SubmittedAt) {
			return p, errors.New("approved_at에 빈 항목이나 submitted_at보다 이른 시각")
		}
		p.ApprovedAt = append(p.ApprovedAt, *at)
	}
	slices.SortFunc(p.ApprovedAt, time.Time.Compare)
	raw, err := nullable[json.RawMessage](m, "execution")
	if err != nil {
		return p, err
	}
	if raw != nil {
		e, err := parseExecution(*raw)
		if err != nil {
			return p, fmt.Errorf("execution: %w", err)
		}
		p.Execution = &e
	}
	p.WrongBlockAt, err = nullable[time.Time](m, "wrong_block_at")
	return p, err
}

func parseExecution(data []byte) (e Execution, err error) {
	m, err := object(data, "started_at", "result", "readback_ok")
	if err != nil {
		return e, err
	}
	if e.StartedAt, err = value[time.Time](m, "started_at"); err != nil {
		return e, err
	}
	if e.Result, err = value[string](m, "result"); err != nil {
		return e, err
	}
	if e.Result != resultApplied && e.Result != resultFailed {
		return e, fmt.Errorf("result %q", e.Result)
	}
	e.ReadbackOK, err = nullable[bool](m, "readback_ok")
	return e, err
}

func parseGateway(data []byte) (g Gateway, err error) {
	m, err := object(data, "name", "observed_at", "rules")
	if err != nil {
		return g, err
	}
	if g.Name, err = value[string](m, "name"); err != nil {
		return g, err
	}
	if !gatewayName.MatchString(g.Name) {
		return g, fmt.Errorf("name %q", g.Name)
	}
	if g.ObservedAt, err = value[time.Time](m, "observed_at"); err != nil {
		return g, err
	}
	g.Rules, err = list(m, "rules", parseRule)
	return g, err
}

func parseRule(data []byte) (r Rule, err error) {
	m, err := object(data, "cidr", "expires_at")
	if err != nil {
		return r, err
	}
	cidr, err := value[string](m, "cidr")
	if err != nil {
		return r, err
	}
	if r.CIDR, err = netip.ParsePrefix(cidr); err != nil {
		return r, fmt.Errorf("cidr: %w", err)
	}
	r.ExpiresAt, err = nullable[time.Time](m, "expires_at")
	return r, err
}
