package sketch

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxServiceBytes = 128

// knownMethods 밖의 메서드는 _OTHER로 바꾼다. 대소문자를 구분한다.
var knownMethods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "DELETE": true,
	"CONNECT": true, "OPTIONS": true, "TRACE": true, "PATCH": true, "QUERY": true,
}

type resourceSpans struct {
	Resource struct {
		Attributes []attribute `json:"attributes"`
	} `json:"resource"`
	ScopeSpans []struct {
		Spans []otlpSpan `json:"spans"`
	} `json:"scopeSpans"`
}

type attribute struct {
	Key   string `json:"key"`
	Value struct {
		StringValue json.RawMessage `json:"stringValue"`
		IntValue    json.RawMessage `json:"intValue"`
	} `json:"value"`
}

type otlpSpan struct {
	TraceID    string          `json:"traceId"`
	SpanID     string          `json:"spanId"`
	Kind       json.RawMessage `json:"kind"`
	Start      json.RawMessage `json:"startTimeUnixNano"`
	End        json.RawMessage `json:"endTimeUnixNano"`
	Attributes []attribute     `json:"attributes"`
	Status     struct {
		Code json.RawMessage `json:"code"`
	} `json:"status"`
}

// parseDocument는 OTLP JSON 요청과 Tempo v2 trace 응답을 읽는다.
// JSON 해석 오류는 문서 내용을 담을 수 있어 ErrBadDocument만 돌려준다.
func parseDocument(line []byte) ([]resourceSpans, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(line, &top); err != nil || top == nil {
		return nil, ErrBadDocument
	}
	if len(top) == 0 {
		return nil, nil
	}
	raw, ok := top["resourceSpans"]
	if !ok {
		var trace map[string]json.RawMessage
		if err := json.Unmarshal(top["trace"], &trace); err != nil {
			return nil, ErrBadDocument
		}
		if raw, ok = trace["resourceSpans"]; !ok {
			return nil, ErrBadDocument
		}
	}
	var out []resourceSpans
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, ErrBadDocument
	}
	return out, nil
}

// find는 같은 키가 둘이면 앞의 것을 돌려준다.
func find(attrs []attribute, key string) (attribute, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return a, true
		}
	}
	return attribute{}, false
}

// stringAttr는 값이 문자열이 아니면 없는 것으로 본다.
func stringAttr(attrs []attribute, key string) (string, bool) {
	a, ok := find(attrs, key)
	if !ok {
		return "", false
	}
	var s *string
	if err := json.Unmarshal(a.Value.StringValue, &s); err != nil || s == nil {
		return "", false
	}
	return *s, true
}

// int64Value는 64비트 정수를 문자열과 숫자 어느 쪽이든 float64를 거치지 않고 읽는다.
func int64Value(raw json.RawMessage) (int64, bool) {
	s := string(raw)
	if strings.HasPrefix(s, `"`) {
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

func intAttr(attrs []attribute, key string) (int64, bool) {
	a, ok := find(attrs, key)
	if !ok {
		return 0, false
	}
	return int64Value(a.Value.IntValue)
}

func (s otlpSpan) isServer() bool {
	k := string(s.Kind)
	return k == "2" || k == `"SPAN_KIND_SERVER"`
}

// times는 시작과 종료(나노초)를 돌려준다. 없거나 int64를 넘거나 순서가 뒤집히면 false다.
func (s otlpSpan) times() (start, end int64, ok bool) {
	start, okStart := int64Value(s.Start)
	end, okEnd := int64Value(s.End)
	return start, end, okStart && okEnd && start > 0 && end > 0 && end >= start
}

func (s otlpSpan) isError() bool {
	if c := string(s.Status.Code); c == "2" || c == `"STATUS_CODE_ERROR"` {
		return true
	}
	code, ok := intAttr(s.Attributes, "http.response.status_code")
	if !ok {
		code, ok = intAttr(s.Attributes, "http.status_code")
	}
	return ok && code >= 500
}

// method는 규칙에 따라 정리한 메서드를 돌려준다. 빈 값은 없는 것으로 본다.
func (s otlpSpan) method() (string, bool) {
	m, ok := stringAttr(s.Attributes, "http.request.method")
	if !ok || m == "" {
		m, ok = stringAttr(s.Attributes, "http.method")
	}
	if !ok || m == "" {
		return "", false
	}
	if !knownMethods[m] {
		return "_OTHER", true
	}
	return m, true
}

func serviceName(attrs []attribute) (string, bool) {
	s, ok := stringAttr(attrs, "service.name")
	if !ok || s == "" || len(s) > maxServiceBytes || !utf8.ValidString(s) ||
		strings.ContainsFunc(s, func(r rune) bool { return r == utf8.RuneError || unicode.IsControl(r) }) {
		return "", false
	}
	return s, true
}
