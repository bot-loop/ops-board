package sketch

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bot-loop/ops-board/internal/otlp"
)

const maxServiceBytes = 128

// knownMethods 밖의 메서드는 _OTHER로 바꾼다. 대소문자를 구분한다.
var knownMethods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "DELETE": true,
	"CONNECT": true, "OPTIONS": true, "TRACE": true, "PATCH": true, "QUERY": true,
}

// isServer, isError, method는 서버 span 판정이다. 문서 해석은 internal/otlp가 한다.
func isServer(s otlp.Span) bool { return s.IsKind(2, "SPAN_KIND_SERVER") }

func isError(s otlp.Span) bool {
	if c := string(s.Status.Code); c == "2" || c == `"STATUS_CODE_ERROR"` {
		return true
	}
	code, ok := otlp.Int(s.Attributes, "http.response.status_code")
	if !ok {
		code, ok = otlp.Int(s.Attributes, "http.status_code")
	}
	return ok && code >= 500
}

// method는 규칙에 따라 정리한 메서드를 돌려준다. 빈 값은 없는 것으로 본다.
func method(s otlp.Span) (string, bool) {
	m, ok := otlp.String(s.Attributes, "http.request.method")
	if !ok || m == "" {
		m, ok = otlp.String(s.Attributes, "http.method")
	}
	if !ok || m == "" {
		return "", false
	}
	if !knownMethods[m] {
		return "_OTHER", true
	}
	return m, true
}

func serviceName(attrs []otlp.Attribute) (string, bool) {
	s, ok := otlp.String(attrs, "service.name")
	if !ok || s == "" || len(s) > maxServiceBytes || !utf8.ValidString(s) ||
		strings.ContainsFunc(s, func(r rune) bool { return r == utf8.RuneError || unicode.IsControl(r) }) {
		return "", false
	}
	return s, true
}
