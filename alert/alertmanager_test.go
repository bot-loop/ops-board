package alert

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/bot-loop/ops-board/internal/backend"
)

func alertmanager(t *testing.T, token string, handler http.HandlerFunc) *Alertmanager {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	a, err := NewAlertmanager(srv.URL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAlertmanagerActive(t *testing.T) {
	a := alertmanager(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/silences" ||
			r.URL.RawQuery != "active=true&expired=false&pending=false" || r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `[{"id":"s1","status":{"state":"active"},"startsAt":"2026-12-22T04:00:00.000Z","endsAt":"2026-12-25T04:00:00.000Z",
			"matchers":[{"name":"alertname","value":"slo-burn","isRegex":false},{"name":"service","value":"","isRegex":true,"isEqual":false}]}]`)
	})
	got, err := a.Active(t.Context())
	if err != nil || len(got) != 1 || got[0].ID != "s1" || got[0].StartsAt.Hour() != 4 || got[0].EndsAt.Day() != 25 ||
		!slices.Equal(got[0].Matchers, []Matcher{equal("alertname", "slo-burn"), {Name: "service", IsRegex: true}}) {
		t.Errorf("%+v %v", got, err)
	}
}

func TestAlertmanagerRejectsResponse(t *testing.T) {
	const times = `"startsAt":"2026-12-22T04:00:00Z","endsAt":"2026-12-25T04:00:00Z"`
	const matchers = `"matchers":[{"name":"a","value":"b","isRegex":false}]`
	for name, body := range map[string]string{
		"not_array":   `{}`,
		"no_id":       `[{` + times + `,` + matchers + `}]`,
		"no_start":    `[{"id":"s","endsAt":"2026-12-25T04:00:00Z",` + matchers + `}]`,
		"no_end":      `[{"id":"s","startsAt":"2026-12-22T04:00:00Z",` + matchers + `}]`,
		"no_matchers": `[{"id":"s",` + times + `,"matchers":[]}]`,
		"no_name":     `[{"id":"s",` + times + `,"matchers":[{"value":"b"}]}]`,
		"no_value":    `[{"id":"s",` + times + `,"matchers":[{"name":"a"}]}]`,
	} {
		a := alertmanager(t, "", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		if got, err := a.Active(t.Context()); !errors.Is(err, backend.ErrBackend) || got != nil {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	a := alertmanager(t, "", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	if _, err := a.Active(t.Context()); !errors.Is(err, backend.ErrBackend) {
		t.Error(err)
	}
	if _, err := NewAlertmanager("am:9093", "", nil); err == nil {
		t.Error("잘못된 주소를 받음")
	}
}
