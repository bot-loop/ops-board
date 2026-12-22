package proposal

// 후보에서 create_issue 제안을 만든다. 계약은 docs/design/v0.2.md의 #10 절에 있다.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/rules"
)

// create_issue 액션 정의의 버전과 상한이다. testdata의 사본과 테스트가 대조한다.
// container와 labels의 상한은 rules.LoadIssueTargets가 지킨다.
const (
	ActionIssue        = "create_issue"
	ActionIssueVersion = "6aa4853a8d67f1db" // ontology 커밋 bad483e의 파일 SHA-256 앞 16자

	maxTitleRunes = 120
	// 정의의 title max_bytes. 120자는 어떤 글자여도 이 안이라 바이트로 따로 자르지 않는다.
	maxTitleBytes = maxTitleRunes * utf8.UTFMax
	maxBodyBytes  = 65536

	bodyName = "body.md"
)

var (
	// ErrNotOpen은 사람이 거절했거나 이미 이슈가 있거나 닫은 후보다.
	ErrNotOpen = errors.New("proposal: open 후보가 아님")
	// ErrNoEvidence는 근거 객체(Endpoint)를 가리킬 메서드와 라우트가 없는 후보다.
	ErrNoEvidence = errors.New("proposal: 근거로 쓸 엔드포인트가 없음")
)

// IssueParams는 create_issue의 파라미터다. 필드 순서는 액션 정의와 같다.
type IssueParams struct {
	Tracker   string   `json:"tracker"`
	Container string   `json:"container"`
	Title     string   `json:"title"`
	Body      string   `json:"body"` // 첨부 이름
	Labels    []string `json:"labels,omitempty"`
	DedupeKey string   `json:"dedupe_key"`
	Evidence  string   `json:"evidence"`
}

// NewIssue는 사람 by가 고른 후보 c의 이슈 제안이다. ev는 느린 후보의 표본 근거다.
// ID의 대상은 후보 지문이다. container를 쓰면 같은 날의 다른 후보가 같은 ID가 되어 사라진다.
func NewIssue(c candidate.Record, t rules.IssueTarget, ev evidence.Evidence, by, reason string, now time.Time) (Document, error) {
	if c.State != candidate.StateOpen {
		return Document{}, fmt.Errorf("%w: %s", ErrNotOpen, c.State)
	}
	if c.Method == "" || c.Route == "" {
		return Document{}, ErrNoEvidence
	}
	body, err := issueBody(c, ev)
	if err != nil {
		return Document{}, err
	}
	p := IssueParams{Tracker: t.Tracker, Container: t.Container, Title: issueTitle(c), Body: bodyName,
		Labels: t.Labels, DedupeKey: c.Fingerprint, Evidence: rules.EndpointID(c.Key)}
	sum := sha256.Sum256(body)
	d := newDocument(ActionIssue, ActionIssueVersion, c.Fingerprint, now)
	d.OnBehalfOf, d.Params, d.Reason = by, p, reason
	d.EvidenceRefs = []string{p.Evidence}
	d.Attachments = []Attachment{{Name: bodyName, SHA256: hex.EncodeToString(sum[:]), Size: len(body), Bytes: body}}
	return d, nil
}

func issueTitle(c candidate.Record) string {
	title := fmt.Sprintf("[성능] %s %s p50 %sms 이상 지연 개선", c.Method, c.Route, number(c.LevelMS))
	if c.Kind == candidate.KindLogError {
		title = fmt.Sprintf("[오류] %s %s 확인", c.Service, c.Template)
	}
	r := []rune(oneLine(title))
	return string(r[:min(len(r), maxTitleRunes)])
}

// issueBody는 상한을 넘으면 표본을 뒤에서부터 뺀다. 표본을 다 빼도 넘으면 ErrRejected다.
func issueBody(c candidate.Record, ev evidence.Evidence) ([]byte, error) {
	for n := len(ev.Samples); n >= 0; n-- {
		if body := renderBody(c, ev, n); len(body) <= maxBodyBytes {
			return []byte(body), nil
		}
	}
	return nil, fmt.Errorf("%w: 본문이 %d바이트를 넘음", ErrRejected, maxBodyBytes)
}

// renderBody는 표본 n개를 넣은 본문이다. 밖에서 온 문자열은 모두 code로 감싼다.
func renderBody(c candidate.Record, ev evidence.Evidence, n int) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	line("## 배경\n")
	line("- 규칙: %s", code(c.RuleID))
	line("- 엔드포인트: %s", code(rules.EndpointID(c.Key)))
	if c.Kind == candidate.KindLogError {
		line("- 로그 템플릿: %s", code(c.Template))
		line("- scope: %s", code(c.Scope))
		line("- 오류 로그: %d건, %d일", c.LogCount, c.LogDays)
	} else {
		line("- 값: p50 %sms 이상인 날 %d일", number(c.LevelMS), c.SlowDays)
	}
	line("- 처음 본 날: %s", code(c.FirstSeenOn))
	line("- 마지막 본 날: %s", code(c.LastSeenOn))
	line("- 되돌아온 횟수: %d", c.ReturnCount)

	line("\n## 근거\n")
	switch {
	case c.Kind == candidate.KindLogError:
		if c.CodeRef == "" {
			line("- 코드 위치: 찾지 못함")
		} else {
			line("- 코드 위치: %s %s", code(c.CodeRepo), code(c.CodeRef))
		}
	case ev.Status != evidence.StatusOK:
		line("- 표본 trace: %s", code(string(ev.Status)))
	default:
		for _, s := range ev.Samples[:n] {
			partial := ""
			if s.Partial {
				partial = ", 일부만 받은 trace"
			}
			line("- 표본 trace %s: %s, %sms%s", code(s.TraceID), code(s.Date), number(s.DurationMS), partial)
			for _, t := range s.TopSpans {
				line("  - 임계 경로: %s, span %d개, 직접 시간 %sms", target(t.Service, t.Name, t.Peer), t.Spans, number(t.SelfMS))
			}
			for _, r := range s.Sequential {
				where := "임계 경로 밖"
				if r.OnCriticalPath {
					where = "임계 경로 위"
				}
				line("  - 순차 호출: %s, %d회, 합 %sms, %s", target(r.Service, r.Name, r.Peer), r.Calls, number(r.TotalMS), where)
			}
		}
		if omitted := len(ev.Samples) - n; omitted > 0 {
			line("- 길이 상한으로 뺀 표본: %d개", omitted)
		}
	}

	line("\n## 할 일\n")
	line("-")

	line("\n## 완료 조건\n")
	if c.Kind == candidate.KindLogError {
		line("- 같은 템플릿의 오류 로그가 다시 나오지 않음")
	} else {
		line("- 업무 시간대 p50이 %sms 아래", number(c.LevelMS))
	}

	line("\n## 후보 지문\n")
	line("%s", code(c.Fingerprint))
	return b.String()
}

func target(service, name, peer string) string {
	out := code(service) + " " + code(name)
	if peer != "" {
		out += " → " + code(peer)
	}
	return out
}

func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// oneLine은 줄바꿈과 제어 문자를 ?로 바꾼다. 방향 제어 같은 서식 문자도 함께 바꾼다.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return '?'
		}
		return r
	}, s)
}

// code는 v를 CommonMark 코드 스팬으로 감싼다. 울타리는 v 안의 가장 긴 백틱 묶음보다 하나 길다.
func code(v string) string {
	v = oneLine(v)
	if v == "" {
		return "-"
	}
	longest, run := 0, 0
	for _, r := range v {
		if r != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", longest+1)
	// 양 끝의 공백 하나씩은 코드 스팬이 떼어 낸다. 백틱이 울타리에 붙거나 원래 공백이 떨어지지 않게 더한다.
	ends := []byte{v[0], v[len(v)-1]}
	if slices.Contains(ends, '`') || (ends[0] == ' ' && ends[1] == ' ') {
		v = " " + v + " "
	}
	return fence + v + fence
}
