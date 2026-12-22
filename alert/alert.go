// Package alert는 규칙이 판정한 알림의 발생과 내보낸 기록을 SQLite 파일 하나에 둔다.
// 계약은 docs/design/v0.2.md의 「패키지 alert」 절에 있다.
package alert

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Severity는 ticket이 page보다 낮다.
type Severity string

const (
	Ticket Severity = "ticket"
	Page   Severity = "page"
)

// SignalState는 규칙이 판정한 대상의 상태다.
type SignalState string

const (
	Firing  SignalState = "firing"
	OK      SignalState = "ok"
	Unknown SignalState = "unknown" // 판정하지 못함. 앞 상태를 그대로 둔다
)

// 알림의 종류다.
const (
	KindFired     = "fired"
	KindEscalated = "escalated" // 같은 발생을 더 낮은 심각도로 내보낸 적이 있음
)

var (
	ErrBadSignal = errors.New("alert: 잘못된 신호")
	ErrBadNotice = errors.New("alert: 없는 알림 id")
	ErrSchema    = errors.New("alert: 알 수 없는 저장소 스키마")
)

// Signal은 규칙이 판정한 대상 하나다.
type Signal struct {
	RuleID, RuleVersion string
	Subject             string // 규칙 안의 대상. 예: SLO id
	Service             string // 없으면 빈 문자열
	State               SignalState
	Severity            Severity // firing에만
	Code                string   // 원인 코드. 예: burn_1h_5m, stopped, collect_stopped
}

// Occurrence는 알림이 열려서 해소되기까지의 한 번이다.
type Occurrence struct {
	Fingerprint              string
	Number                   int // 1부터
	RuleID, Subject, Service string
	Severity                 Severity // 지금 심각도. 해소됐으면 마지막 값
	Code                     string
	FiredAt                  time.Time
	EscalatedAt              time.Time // 이번 발생에서 ticket이 page로 오른 시각. 없으면 zero
	ResolvedAt               time.Time // 열려 있으면 zero
}

// Notice는 내보낼 알림 한 건이다.
type Notice struct {
	ID string // <지문>-<발생 번호>-<심각도>
	Occurrence
	Kind string
}

// MarshalJSON은 모든 명령이 함께 쓰는 알림의 모양이다.
func (n Notice) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID          string   `json:"notice_id"`
		Kind        string   `json:"kind"`
		Fingerprint string   `json:"fingerprint"`
		Occurrence  int      `json:"occurrence"`
		RuleID      string   `json:"rule_id"`
		Subject     string   `json:"subject"`
		Service     string   `json:"service"`
		Severity    Severity `json:"severity"`
		Code        string   `json:"code"`
		FiredAt     string   `json:"fired_at"`
	}{n.ID, n.Kind, n.Fingerprint, n.Number, n.RuleID, n.Subject, n.Service, n.Severity, n.Code,
		n.FiredAt.UTC().Format(time.RFC3339)})
}

// Fingerprint는 규칙 id와 대상의 지문이다. 심각도와 규칙 버전이 바뀌어도 같은 알림이다.
func Fingerprint(ruleID, subject string) string {
	sum := sha256.Sum256([]byte("ops-board.alert.v1\x00" + ruleID + "\x00" + subject))
	return hex.EncodeToString(sum[:])
}

// Labels는 Alertmanager 형식의 라벨이다.
func Labels(o Occurrence) map[string]string {
	l := map[string]string{"alertname": o.RuleID, "subject": o.Subject, "severity": string(o.Severity)}
	if o.Service != "" {
		l["service"] = o.Service
	}
	return l
}

func noticeID(o Occurrence) string {
	return fmt.Sprintf("%s-%d-%s", o.Fingerprint, o.Number, o.Severity)
}
