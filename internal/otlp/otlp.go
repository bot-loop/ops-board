// Package otlp는 OTLP JSON 요청과 Tempo v2 trace 응답의 span을 읽는다.
// 계약은 docs/design/v0.1.md의 #5 절에 있다.
package otlp

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// ErrBadDocument의 문구에는 문서 내용을 넣지 않는다.
var ErrBadDocument = errors.New("otlp: 읽을 수 없는 문서")

// ResourceSpans는 resource 하나와 그 span들이다.
type ResourceSpans struct {
	Resource struct {
		Attributes []Attribute `json:"attributes"`
	} `json:"resource"`
	ScopeSpans []struct {
		Spans []Span `json:"spans"`
	} `json:"scopeSpans"`
}

// Attribute는 속성 하나다.
type Attribute struct {
	Key   string `json:"key"`
	Value struct {
		StringValue json.RawMessage `json:"stringValue"`
		IntValue    json.RawMessage `json:"intValue"`
		BoolValue   json.RawMessage `json:"boolValue"`
	} `json:"value"`
}

// Text는 문자열이 아닌 값이 와도 문서를 거부하지 않고 빈 문자열로 읽는다.
type Text string

// UnmarshalJSON은 json.Unmarshaler를 만족한다.
func (t *Text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = Text(s)
	}
	return nil
}

// Span은 span 하나다.
type Span struct {
	TraceID      string          `json:"traceId"`
	SpanID       string          `json:"spanId"`
	ParentSpanID Text            `json:"parentSpanId"`
	Name         Text            `json:"name"`
	Kind         json.RawMessage `json:"kind"`
	Start        json.RawMessage `json:"startTimeUnixNano"`
	End          json.RawMessage `json:"endTimeUnixNano"`
	Attributes   []Attribute     `json:"attributes"`
	Status       struct {
		Code json.RawMessage `json:"code"`
	} `json:"status"`
}

// Parse는 OTLP JSON 요청과 Tempo v2 trace 응답을 읽는다.
// JSON 해석 오류는 문서 내용을 담을 수 있어 ErrBadDocument만 돌려준다.
func Parse(line []byte) ([]ResourceSpans, error) {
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
	// ProtoJSON은 필드의 null은 허용하고 repeated 필드 안의 null은 금지한다.
	var elements []*ResourceSpans
	if err := json.Unmarshal(raw, &elements); err != nil || slices.Contains(elements, nil) {
		return nil, ErrBadDocument
	}
	var out []ResourceSpans
	for _, e := range elements {
		out = append(out, *e)
	}
	return out, nil
}

// find는 같은 키가 둘이면 앞의 것을 돌려준다.
func find(attrs []Attribute, key string) (Attribute, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return a, true
		}
	}
	return Attribute{}, false
}

// String은 값이 문자열이 아니면 없는 것으로 본다.
func String(attrs []Attribute, key string) (string, bool) {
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

// Int는 정수 속성을 읽는다.
func Int(attrs []Attribute, key string) (int64, bool) {
	a, ok := find(attrs, key)
	if !ok {
		return 0, false
	}
	return int64Value(a.Value.IntValue)
}

// Bool은 값이 참거짓이 아니면 없는 것으로 본다.
func Bool(attrs []Attribute, key string) (bool, bool) {
	a, ok := find(attrs, key)
	if !ok {
		return false, false
	}
	var b *bool
	if err := json.Unmarshal(a.Value.BoolValue, &b); err != nil || b == nil {
		return false, false
	}
	return *b, true
}

// Times는 시작과 종료(나노초)를 돌려준다. 없거나 int64를 넘거나 순서가 뒤집히면 false다.
func (s Span) Times() (start, end int64, ok bool) {
	start, okStart := int64Value(s.Start)
	end, okEnd := int64Value(s.End)
	return start, end, okStart && okEnd && start > 0 && end > 0 && end >= start
}

// IsKind는 kind가 그 번호나 이름인지 본다.
func (s Span) IsKind(number int, name string) bool {
	k := string(s.Kind)
	return k == strconv.Itoa(number) || k == `"`+name+`"`
}
