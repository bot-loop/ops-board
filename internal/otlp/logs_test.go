package otlp

import (
	"errors"
	"testing"
)

func TestParseLogsReadsFields(t *testing.T) {
	doc := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]},` +
		`"scopeLogs":[{"scope":{"name":"worker"},"logRecords":[` +
		`{"timeUnixNano":"5","severityNumber":17,"body":{"stringValue":"boom"}},` +
		`{"timeUnixNano":"0","observedTimeUnixNano":9,"severityText":"fatal","body":{"kvlistValue":{}},` +
		`"attributes":[{"key":"exception.type","value":{"stringValue":"IOError"}},{"key":"exception.message","value":{"stringValue":"closed"}}]},` +
		`{"severityNumber":9,"severityText":"ERROR"}]}]}]}`
	rs, err := ParseLogs([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := String(rs[0].Resource.Attributes, "service.name"); !ok || name != "api" || rs[0].ScopeLogs[0].Scope.Name != "worker" {
		t.Fatalf("resource = %+v", rs[0])
	}
	for i, want := range []struct {
		nanos   int64
		isError bool
		message string
	}{{5, true, "boom"}, {9, true, "IOError: closed"}, {0, false, ""}} {
		r := rs[0].ScopeLogs[0].LogRecords[i]
		nanos, hasTime := r.Nanos()
		message, hasMessage := r.Message()
		if nanos != want.nanos || hasTime != (want.nanos != 0) || r.IsError() != want.isError ||
			message != want.message || hasMessage != (want.message != "") {
			t.Errorf("%d: %d %v %v %q", i, nanos, hasTime, r.IsError(), message)
		}
	}
}

func TestParseLogsRejects(t *testing.T) {
	for _, d := range []string{
		`[]`, `null`, `x`, `{"resourceSpans":[]}`, `{"resourceLogs":[],"resourceSpans":[]}`, `{"resourceMetrics":[]}`,
		`{"resourceLogs":[null]}`, `{"resourceLogs":1}`,
		`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"severityNumber":"SEVERITY_NUMBER_ERROR"}]}]}]}`,
	} {
		if _, err := ParseLogs([]byte(d)); !errors.Is(err, ErrBadDocument) {
			t.Errorf("%s: err = %v", d, err)
		}
	}
	for _, d := range []string{`{}`, `{"resourceLogs":[]}`, `{"resourceLogs":null}`} {
		if rs, err := ParseLogs([]byte(d)); err != nil || len(rs) != 0 {
			t.Errorf("%s: %v %v", d, rs, err)
		}
	}
}
