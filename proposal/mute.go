package proposal

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bot-loop/ops-board/alert"
)

// mute_alert 액션 정의의 버전과 상한이다. testdata의 사본과 테스트가 대조한다.
const (
	ActionMute        = "mute_alert"
	ActionMuteVersion = "41ebe215fcd35f36" // ontology 커밋 bad483e의 파일 SHA-256 앞 16자

	maxMuteSeconds  = 604800
	maxMatchers     = 16
	maxMatcherBytes = 256
	maxReasonChars  = 512
	maxReasonBytes  = 2048
)

// ErrRejected는 넓거나 만료가 없는 음소거처럼 제안으로 낼 수 없는 파라미터다.
var ErrRejected = errors.New("proposal: 거부한 파라미터")

// MuteParams는 mute_alert의 파라미터다.
type MuteParams struct {
	Alert    string   `json:"alert"`
	Matchers []string `json:"matchers"`
	Duration int64    `json:"duration"` // 초
	Reason   string   `json:"reason"`
}

var (
	matcherForm = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*)(=~|!=|!~|=)"((?:[^"\\\n]|\\["\\n])*)"$`)
	escapeValue = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	readValue   = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n")
	// 음소거를 알림 하나로 좁히는 라벨. 적지 않은 라벨은 아무 값에나 맞는다.
	requiredMatchers = []string{"alertname", "subject", "severity"}
)

// NewMute는 발생 o의 알림을 ticket에서만 음소거하는 제안이다. others는 저장소의 발생이고 지문이 같은 것은 건너뛴다.
func NewMute(o alert.Occurrence, others []alert.Occurrence, duration time.Duration, reason string, now time.Time) (Document, error) {
	o.Severity = alert.Ticket // 호출 알림은 음소거하지 않는다
	target := alert.Labels(o)
	p := MuteParams{Alert: "alert:" + o.Fingerprint, Duration: int64(duration / time.Second), Reason: reason}
	for _, name := range slices.Sorted(maps.Keys(target)) {
		p.Matchers = append(p.Matchers, name+`="`+escapeValue.Replace(target[name])+`"`)
	}
	var labels []map[string]string
	for _, other := range others {
		if other.Fingerprint != o.Fingerprint {
			labels = append(labels, alert.Labels(other))
		}
	}
	if err := CheckMute(p, target, labels); err != nil {
		return Document{}, err
	}
	d := newDocument(ActionMute, ActionMuteVersion, p.Alert, now)
	d.Params, d.Reason = p, reason
	d.EvidenceRefs = []string{fmt.Sprintf("alert:%s/%d", o.Fingerprint, o.Number)}
	return d, nil
}

// CheckMute는 p가 만료와 이유가 있고 target 라벨의 알림 하나에만 맞는지 본다.
func CheckMute(p MuteParams, target map[string]string, others []map[string]string) error {
	reject := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrRejected}, args...)...)
	}
	if strings.TrimSpace(p.Reason) == "" {
		return reject("reason이 비어 있음")
	}
	if utf8.RuneCountInString(p.Reason) > maxReasonChars || len(p.Reason) > maxReasonBytes {
		return reject("reason이 %d자나 %d바이트를 넘음", maxReasonChars, maxReasonBytes)
	}
	if p.Duration <= 0 || p.Duration > maxMuteSeconds {
		return reject("duration은 1~%d초: %d", maxMuteSeconds, p.Duration)
	}
	if len(p.Matchers) > maxMatchers {
		return reject("matchers가 %d개를 넘음", maxMatchers)
	}
	matchers := map[string]string{}
	for _, m := range p.Matchers {
		if len(m) > maxMatcherBytes {
			return reject("매처가 %d바이트를 넘음", maxMatcherBytes)
		}
		parts := matcherForm.FindStringSubmatch(m)
		if parts == nil || parts[2] != "=" {
			return reject("=만 받음: %q", m)
		}
		name, value := parts[1], readValue.Replace(parts[3])
		if value == "" {
			return reject("빈 값: %q", m)
		}
		if _, ok := matchers[name]; ok {
			return reject("%s 반복", name)
		}
		matchers[name] = value
	}
	for _, name := range requiredMatchers {
		if _, ok := matchers[name]; !ok {
			return reject("%s 매처 없음", name)
		}
	}
	matches := func(labels map[string]string) bool {
		for name, value := range matchers {
			if labels[name] != value {
				return false
			}
		}
		return true
	}
	if !matches(target) {
		return reject("대상 알림에 맞지 않음")
	}
	if slices.ContainsFunc(others, matches) {
		return reject("다른 알림에도 맞음")
	}
	return nil
}
