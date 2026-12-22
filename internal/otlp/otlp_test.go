package otlp

import (
	"errors"
	"strings"
	"testing"
)

func TestParseReadsSpanFields(t *testing.T) {
	doc := `{"trace":{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]},` +
		`"scopeSpans":[{"spans":[{"spanId":"b","parentSpanId":"a","name":"GET /x","kind":"SPAN_KIND_CLIENT",` +
		`"startTimeUnixNano":"5","endTimeUnixNano":7,"attributes":[{"key":"n","value":{"intValue":"3"}},` +
		`{"key":"b","value":{"boolValue":false}},{"key":"s","value":{"stringValue":"v"}},{"key":"s","value":{"stringValue":"w"}}]},` +
		`{"name":1,"parentSpanId":{},"kind":3}]}]}]}}`
	rs, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	sp := rs[0].ScopeSpans[0].Spans[0]
	start, end, ok := sp.Times()
	if sp.ParentSpanID != "a" || sp.Name != "GET /x" || !ok || start != 5 || end != 7 {
		t.Fatalf("span = %+v", sp)
	}
	if !sp.IsKind(3, "SPAN_KIND_CLIENT") || sp.IsKind(2, "SPAN_KIND_SERVER") {
		t.Errorf("kind = %s", sp.Kind)
	}
	if v, ok := Int(sp.Attributes, "n"); !ok || v != 3 {
		t.Errorf("int = %v %v", v, ok)
	}
	if v, ok := Bool(sp.Attributes, "b"); !ok || v {
		t.Errorf("bool = %v %v", v, ok)
	}
	if _, ok := Bool(sp.Attributes, "n"); ok {
		t.Error("정수를 참거짓으로 읽음")
	}
	if v, ok := String(sp.Attributes, "s"); !ok || v != "v" {
		t.Errorf("string = %q %v", v, ok)
	}
	// 문자열이 아닌 name과 parentSpanId는 문서를 거부하지 않고 없는 것으로 본다.
	other := rs[0].ScopeSpans[0].Spans[1]
	if other.Name != "" || other.ParentSpanID != "" || !other.IsKind(3, "SPAN_KIND_CLIENT") {
		t.Errorf("span = %+v", other)
	}
}

func TestParseRejects(t *testing.T) {
	for _, d := range []string{`[]`, `null`, `{"trace":{}}`, `{"resourceMetrics":[]}`, `{"resourceSpans":1}`, `{"a":"secret-value"} x`} {
		_, err := Parse([]byte(d))
		if !errors.Is(err, ErrBadDocument) || strings.Contains(err.Error(), "secret-value") {
			t.Errorf("%s: err = %v", d, err)
		}
	}
	if rs, err := Parse([]byte(`{}`)); err != nil || len(rs) != 0 {
		t.Errorf("빈 문서: %v %v", rs, err)
	}
}
