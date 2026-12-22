package metrics

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/internal/backend"
)

func prometheus(t *testing.T, handler http.HandlerFunc) *Prometheus {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	p, err := NewPrometheus(srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func respond(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

var at = time.Date(2026, 12, 22, 4, 6, 0, 500e6, time.UTC)

func TestInstant(t *testing.T) {
	var got string
	p := prometheus(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + " " + r.URL.Query().Get("query") + " " + r.URL.Query().Get("time")
		respond(`{"status":"success","infos":["x"],"data":{"resultType":"vector","result":[{"metric":{"a":"b"},"value":[1797912360,"1303.5"]}]}}`)(w, r)
	})
	series, err := p.Instant(t.Context(), "up", at)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/api/v1/query up 1797912360" || len(series) != 1 || series[0].Labels["a"] != "b" ||
		len(series[0].Points) != 1 || series[0].Points[0].Value != 1303.5 || series[0].Points[0].At.Unix() != 1797912360 {
		t.Fatalf("%s %+v", got, series)
	}
	empty, err := prometheus(t, respond(`{"status":"success","data":{"resultType":"vector","result":[]}}`)).Instant(t.Context(), "up", at)
	if err != nil || len(empty) != 0 {
		t.Fatal(empty, err)
	}
}

func TestRange(t *testing.T) {
	var got string
	p := prometheus(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		got = r.URL.Path + " " + q.Get("query") + " " + q.Get("start") + " " + q.Get("end") + " " + q.Get("step")
		respond(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[1797912000,"1"],[1797912300,"2.5"]]}]}}`)(w, r)
	})
	series, err := p.Range(t.Context(), "up", at.Add(-time.Hour), at, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/api/v1/query_range up 1797908760 1797912360 300" || len(series) != 1 || len(series[0].Points) != 2 ||
		series[0].Points[1].Value != 2.5 || series[0].Points[1].At.Unix() != 1797912300 {
		t.Fatalf("%s %+v", got, series)
	}
	for name, body := range map[string]string{
		"warnings":          `{"status":"success","warnings":["partial"],"data":{"resultType":"matrix","result":[]}}`,
		"wrong_result_type": `{"status":"success","data":{"resultType":"vector","result":[]}}`,
		"inf":               `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[1,"1"],[2,"+Inf"]]}]}}`,
	} {
		_, err := prometheus(t, respond(body)).Range(t.Context(), "up", at, at, time.Minute)
		var be *backend.Error
		if !errors.As(err, &be) || be.Reason != "bad_response" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestPrometheusRejects(t *testing.T) {
	vector := func(value string) string {
		return `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":` + value + `}]}}`
	}
	for name, body := range map[string]string{
		"warnings":          `{"status":"success","warnings":["partial"],"data":{"resultType":"vector","result":[]}}`,
		"nan":               vector(`[1,"NaN"]`),
		"inf":               vector(`[1,"+Inf"]`),
		"not_number":        vector(`[1,"x"]`),
		"short_value":       vector(`[1]`),
		"wrong_result_type": `{"status":"success","data":{"resultType":"matrix","result":[]}}`,
		"status_error":      `{"status":"error","data":{"resultType":"vector","result":[]}}`,
		"no_result":         `{"status":"success","data":{"resultType":"vector"}}`,
		"not_json":          "no",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := prometheus(t, respond(body)).Instant(t.Context(), "up", at)
			var be *backend.Error
			if !errors.As(err, &be) || be.Reason != "bad_response" {
				t.Fatalf("err = %v", err)
			}
		})
	}
	_, err := prometheus(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}).Instant(t.Context(), "up", at)
	if !errors.Is(err, backend.ErrBackend) {
		t.Errorf("err = %v", err)
	}
}

func TestSelectorEscapesValues(t *testing.T) {
	s := Selector{Metric: "m_total", Labels: map[string]string{"b": "x\"} or up{a=\"", "a": "1\\\n2"}}
	want := `m_total{a="1\\\n2",b="x\"} or up{a=\""}`
	if got := s.String(); got != want {
		t.Errorf("got %s", got)
	}
}

func TestIncrease(t *testing.T) {
	s := Selector{Metric: "m", Labels: map[string]string{"service_name": "a", "le": "1000.0"}}
	if got, want := Increase(s, time.Hour), `sum(increase(m{le="1000.0",service_name="a"}[3600s]))`; got != want {
		t.Errorf("got %s", got)
	}
	if got, want := IncreaseOffset(Selector{Metric: "m"}, time.Hour, 168*time.Hour), `sum(increase(m[3600s] offset 604800s))`; got != want {
		t.Errorf("got %s", got)
	}
}
