package sketch

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestIngestAcceptsTempoV2Document(t *testing.T) {
	s := open(t, DefaultConfig())
	end := now.Add(-time.Minute).UnixNano()
	doc := fmt.Sprintf(`{"trace":{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]},`+
		`"scopeSpans":[{"spans":[{"traceId":"q83v","spanId":"AAE=","kind":"SPAN_KIND_SERVER","startTimeUnixNano":%d,"endTimeUnixNano":"%d",`+
		`"status":{"code":"STATUS_CODE_ERROR"},"unknown":1,"attributes":[{"key":"http.method","value":{"stringValue":"PROPFIND"}},`+
		`{"key":"http.route","value":{"stringValue":"/a"}}]}]}]}]}}`, end-int64(time.Second), end)
	r := ingestDoc(t, s, doc)
	if r.Accepted != 1 {
		t.Fatalf("report = %+v", r)
	}
	got := merged(t, s)
	if len(got) != 1 || got[0].Key != (Key{"api", "_OTHER", "/a"}) || got[0].Errors != 1 {
		t.Fatalf("merged = %+v", got)
	}
	within(t, got[0].P50, 1000)
}

func TestIngestAttributeRules(t *testing.T) {
	s := open(t, DefaultConfig())
	base := span{service: "api", method: "GET", route: "/a", end: now}
	cases := []struct {
		name  string
		edit  func(string) string
		check func(Report) int64
	}{
		{"no_service", replace(`"service.name"`, `"other"`), func(r Report) int64 { return r.NoService }},
		{"long_service", replace(`"api"`, `"`+strings.Repeat("a", 129)+`"`), func(r Report) int64 { return r.NoService }},
		{"control_service", replace(`"api"`, `"a\u0001"`), func(r Report) int64 { return r.NoService }},
		{"no_method", replace(`"http.request.method"`, `"x"`), func(r Report) int64 { return r.NoMethod }},
		{"int_route", replace(`{"stringValue":"/a"}`, `{"intValue":"1"}`), func(r Report) int64 { return r.NoRoute }},
		{"number_route", replace(`{"stringValue":"/a"}`, `{"stringValue":5}`), func(r Report) int64 { return r.NoRoute }},
		{"empty_route", replace(`{"stringValue":"/a"}`, `{"stringValue":""}`), func(r Report) int64 { return r.RawRoute }},
		{"client", replace(`"kind":2`, `"kind":3`), func(r Report) int64 { return r.NotServer }},
	}
	for _, c := range cases {
		r := ingestDoc(t, s, c.edit(doc(base)))
		if c.check(r) != 1 || r.Accepted != 0 {
			t.Errorf("%s: report = %+v", c.name, r)
		}
	}
}

func replace(old, new string) func(string) string {
	return func(s string) string { return strings.Replace(s, old, new, 1) }
}

func TestIngestRejectsUnknownDocument(t *testing.T) {
	s := open(t, DefaultConfig())
	for _, d := range []string{`{"resourceMetrics":[]}`, `{"batches":[]}`, `[]`, `null`, `{"resourceSpans":1}`, `{"trace":{}}`, `{"a":"secret-value"} x`} {
		_, err := s.IngestOTLP(t.Context(), strings.NewReader(d), now)
		if !errors.Is(err, ErrBadDocument) {
			t.Errorf("%s: err = %v", d, err)
		} else if strings.Contains(err.Error(), "secret-value") {
			t.Errorf("오류 문구에 문서 내용이 있음: %v", err)
		}
	}
	if r := ingestDoc(t, s, "{}\r\n\n"); r.Documents != 1 || r.Spans != 0 {
		t.Fatalf("report = %+v", r)
	}
}

// span이 하나도 없는 새 문서만 센다. 같은 문서를 다시 넣은 것은 중복으로만 센다.
func TestIngestCountsEmptyDocuments(t *testing.T) {
	s := open(t, DefaultConfig())
	docs := strings.Join([]string{
		`{}`,
		`{"resourceSpans":null}`,
		`{"resourceSpans":[]}`,
		`{"trace":{"resourceSpans":null}}`,
		`{"resourceSpans":[{"scopeSpans":[{"spans":[]}]}]}`,
		doc(get("x", "/a")),
		`{}`,
	}, "\n")
	r := ingestDoc(t, s, docs)
	if r.Documents != 7 || r.DuplicateDocuments != 1 || r.EmptyDocuments != 5 || r.Spans != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestIngestRejectsOversizedLine(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxDocumentBytes = 10_000 // bufio 버퍼(4096)보다 커야 이어 읽는 경로를 지남
	s := open(t, cfg)
	line := func(n int) string { return "{}" + strings.Repeat(" ", n-2) + "\r\n" }
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(line(cfg.MaxDocumentBytes)), now); err != nil {
		t.Fatalf("상한과 같은 길이: %v", err)
	}
	_, err := s.IngestOTLP(t.Context(), strings.NewReader(line(cfg.MaxDocumentBytes+1)), now)
	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Fatalf("err = %v", err)
	}
}
