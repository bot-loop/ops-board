package evidence

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// fake는 날짜(From의 Unix 초)별 검색 결과와 trace를 돌려주고 부른 것을 적는다.
type fake struct {
	matches  map[int64][]Match
	traces   map[string]Trace
	fail     map[string]error // trace ID나 "search"
	searched []EndpointQuery
	read     []string
}

func (f *fake) EndpointTraces(_ context.Context, q EndpointQuery) ([]Match, error) {
	f.searched = append(f.searched, q)
	return slices.Clone(f.matches[q.From.Unix()]), f.fail["search"]
}

func (f *fake) Trace(_ context.Context, id string) (Trace, error) {
	f.read = append(f.read, id)
	if err := f.fail[id]; err != nil {
		return Trace{}, err
	}
	t, ok := f.traces[id]
	if !ok {
		return Trace{}, ErrTraceNotFound
	}
	return t, nil
}

func day(n int) SlowDay {
	from := time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC)
	return SlowDay{Date: from.Format(time.DateOnly), From: from, To: from.Add(9 * time.Hour), P50: 400 * time.Millisecond}
}

func match(id string, ms int) Match {
	return Match{TraceID: id, SpanID: "r", Duration: time.Duration(ms) * time.Millisecond}
}

func trace(id string) Trace {
	return Trace{ID: id, Spans: []Span{{ID: "r", Service: "api", Name: "GET /x", Kind: KindServer, Start: 0, End: 400_000_000}}}
}

func request(days ...SlowDay) Request {
	return Request{MinDuration: 300 * time.Millisecond, Days: days, SampleTraces: 2, TopSpans: 1, SequentialMinCalls: 2}
}

func ids(e Evidence) string {
	var out []string
	for _, s := range e.Samples {
		out = append(out, s.Date+" "+s.TraceID)
	}
	return strings.Join(out, ",")
}

func TestCollectPicksNearP50FromRecentDay(t *testing.T) {
	f := &fake{
		matches: map[int64][]Match{
			day(21).From.Unix(): {match("far", 900), match("gone", 400), match("b", 390), match("bad", 401), match("a", 410)},
			day(18).From.Unix(): {match("old", 400)},
		},
		traces: map[string]Trace{"a": trace("a"), "b": trace("b"), "far": trace("far"), "old": trace("old"), "bad": {ID: "bad"}},
	}
	got := Collect(t.Context(), f, request(day(18), day(21)))
	// p50에 가까운 순(같으면 ID 순): gone, bad, a, b, far. 없는 trace와 루트 없는 trace는 건너뛴다.
	if got.Status != StatusOK || ids(got) != "2026-12-21 a,2026-12-21 b" || strings.Join(f.read, ",") != "gone,bad,a,b" {
		t.Fatalf("%s %s %v", got.Status, ids(got), f.read)
	}
	if len(f.searched) != 1 || f.searched[0].Limit != 20 || f.searched[0].MinDuration != 300*time.Millisecond || !f.searched[0].To.Equal(day(21).To) {
		t.Errorf("searched = %+v", f.searched)
	}
}

func TestCollectFallsBackUpToThreeDays(t *testing.T) {
	f := &fake{
		matches: map[int64][]Match{day(18).From.Unix(): {match("gone", 400)}, day(17).From.Unix(): {match("a", 400)}},
		traces:  map[string]Trace{"a": trace("a")},
	}
	got := Collect(t.Context(), f, request(day(16), day(17), day(18), day(21)))
	if got.Status != StatusOK || ids(got) != "2026-12-17 a" || len(f.searched) != 3 {
		t.Fatalf("%+v %d", got, len(f.searched))
	}
	// 네 번째 날은 찾지 않는다.
	f.searched = nil
	got = Collect(t.Context(), f, request(day(17), day(18), day(21), day(22)))
	if got.Status != StatusNoSample || got.Samples != nil || len(f.searched) != 3 {
		t.Fatalf("%+v %d", got, len(f.searched))
	}
}

func TestCollectUnavailable(t *testing.T) {
	matches := map[int64][]Match{day(21).From.Unix(): {match("a", 400), match("b", 500)}}
	traces := map[string]Trace{"a": trace("a")}
	for name, c := range map[string]struct {
		fail   map[string]error
		reason string
	}{
		"search": {map[string]error{"search": &BackendError{Reason: "http_500"}}, "http_500"},
		"trace":  {map[string]error{"b": &BackendError{Reason: "timeout"}}, "timeout"},
		"other":  {map[string]error{"a": errors.New("secret-body")}, "bad_response"},
	} {
		got := Collect(t.Context(), &fake{matches: matches, traces: traces, fail: c.fail}, request(day(21)))
		if got.Status != StatusUnavailable || got.Reason != c.reason || got.Samples != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestCollectSummarizesSample(t *testing.T) {
	c := tempo(t, "", func(w http.ResponseWriter, r *http.Request) {
		name := "tempo-trace.json"
		if r.URL.Path == "/api/search" {
			name = "tempo-search.json"
		}
		respond(fixture(t, name))(w, r)
	})
	req := request(day(21))
	req.TopSpans, req.SequentialMinCalls = 5, 5
	b, err := json.Marshal(Collect(t.Context(), c, req))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"status":"ok","samples":[{"trace_id":"0ab1ebcdd367647c027d64b0e294c47f","date":"2026-12-21","duration_ms":375.381,` +
		`"partial":false,"dropped_spans":0,"top_spans":[` +
		`{"service":"orders","name":"GET /stock/{id}","peer":"inventory","spans":6,"self_ms":372},` +
		`{"service":"orders","name":"GET /orders/{id}","peer":"","spans":1,"self_ms":3.381}],` +
		`"sequential":[{"service":"orders","name":"GET /stock/{id}","peer":"inventory","calls":6,"total_ms":372,"on_critical_path":true}]}]}`
	if string(b) != want {
		t.Fatalf("%s", b)
	}
}

func TestCollectMasksNames(t *testing.T) {
	span := func(id, parent, name, peer string, start, end string) string {
		return `{"spanId":"` + id + `","parentSpanId":"` + parent + `","name":"` + name + `","kind":3,"startTimeUnixNano":"` + start +
			`","endTimeUnixNano":"` + end + `","attributes":[{"key":"server.address","value":{"stringValue":"` + peer + `"}}]}`
	}
	body := `{"trace":{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop-54321"}}]},"scopeSpans":[{"spans":[` +
		span("00f067aa0ba902b7", "", "GET /x", "", "1", "400") + "," +
		span("1000000000000001", "00f067aa0ba902b7", "GET /stock/12345", "me@example.com", "10", "20") + "," +
		span("1000000000000002", "00f067aa0ba902b7", "GET /stock/67890", "you@example.com", "20", "30") + `]}]}]}}`
	c := tempo(t, "", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			body := fixture(t, "tempo-search.json")
			respond(body)(w, r)
			return
		}
		respond(body)(w, r)
	})
	got := Collect(t.Context(), c, request(day(21)))
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"12345", "67890", "54321", "example.com"} {
		if strings.Contains(string(b), raw) {
			t.Errorf("%s가 남음: %s", raw, b)
		}
	}
	if got.Samples[0].TopSpans[0].Service != "shop-*" || got.Samples[0].Sequential[0].Service != "shop-*" {
		t.Errorf("service = %s", b)
	}
	// 가린 이름으로 묶으므로 두 호출이 같은 대상이다.
	if got.Status != StatusOK || len(got.Samples[0].Sequential) != 1 || got.Samples[0].Sequential[0].Calls != 2 {
		t.Fatalf("%s", b)
	}
}
