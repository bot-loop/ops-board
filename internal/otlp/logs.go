package otlp

import (
	"encoding/json"
	"slices"
	"strings"
)

// severityError는 SEVERITY_NUMBER_ERROR다.
const severityError = 17

// ResourceLogs는 resource 하나와 그 로그 기록이다.
type ResourceLogs struct {
	Resource struct {
		Attributes []Attribute `json:"attributes"`
	} `json:"resource"`
	ScopeLogs []struct {
		Scope struct {
			Name Text `json:"name"`
		} `json:"scope"`
		LogRecords []LogRecord `json:"logRecords"`
	} `json:"scopeLogs"`
}

// LogRecord는 로그 기록 하나다. OTLP JSON의 열거형은 정수라 severityNumber가 문자열이면 문서를 거부한다.
type LogRecord struct {
	Time           json.RawMessage `json:"timeUnixNano"`
	ObservedTime   json.RawMessage `json:"observedTimeUnixNano"`
	SeverityNumber int32           `json:"severityNumber"`
	SeverityText   Text            `json:"severityText"`
	Body           struct {
		StringValue json.RawMessage `json:"stringValue"`
	} `json:"body"`
	Attributes []Attribute `json:"attributes"`
}

// ParseLogs는 ExportLogsServiceRequest JSON 하나를 읽는다. {}는 빈 요청이고,
// resourceSpans가 있거나 resourceLogs가 없는 문서는 ErrBadDocument다.
func ParseLogs(line []byte) ([]ResourceLogs, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(line, &top); err != nil || top == nil {
		return nil, ErrBadDocument
	}
	if len(top) == 0 {
		return nil, nil
	}
	raw, ok := top["resourceLogs"]
	if _, spans := top["resourceSpans"]; spans || !ok {
		return nil, ErrBadDocument
	}
	var elements []*ResourceLogs
	if err := json.Unmarshal(raw, &elements); err != nil || slices.Contains(elements, nil) {
		return nil, ErrBadDocument
	}
	var out []ResourceLogs
	for _, e := range elements {
		out = append(out, *e)
	}
	return out, nil
}

// Nanos는 발생 시각이다. timeUnixNano가 없거나 0이면 observedTimeUnixNano를 쓴다.
func (r LogRecord) Nanos() (int64, bool) {
	for _, raw := range []json.RawMessage{r.Time, r.ObservedTime} {
		if n, ok := int64Value(raw); ok && n > 0 {
			return n, true
		}
	}
	return 0, false
}

// IsError는 severityNumber가 ERROR 이상인지 본다. 번호가 없거나 0일 때만 severityText를 본다.
func (r LogRecord) IsError() bool {
	if r.SeverityNumber != 0 {
		return r.SeverityNumber >= severityError
	}
	return strings.EqualFold(string(r.SeverityText), "ERROR") || strings.EqualFold(string(r.SeverityText), "FATAL")
}

// Message는 문자열 body다. 문자열이 아니거나 비었으면 exception.type과 exception.message를 쓴다.
func (r LogRecord) Message() (string, bool) {
	var body string
	if json.Unmarshal(r.Body.StringValue, &body) == nil && strings.TrimSpace(body) != "" {
		return body, true
	}
	var parts []string
	for _, key := range []string{"exception.type", "exception.message"} {
		if v, ok := String(r.Attributes, key); ok && v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, ": "), len(parts) > 0
}
