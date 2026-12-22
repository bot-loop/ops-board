package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/bot-loop/ops-board/internal/backend"
)

// Alertmanager는 음소거 목록을 읽는다. 쓰는 메서드는 없다.
type Alertmanager struct{ client *backend.Client }

var _ Silences = (*Alertmanager)(nil)

// NewAlertmanager의 주소와 토큰 규칙은 backend.New와 같다.
func NewAlertmanager(baseURL, token string, client *http.Client) (*Alertmanager, error) {
	c, err := backend.New(baseURL, token, client)
	if err != nil {
		return nil, fmt.Errorf("alert: Alertmanager(토큰은 OPSBOARD_ALERTMANAGER_TOKEN): %w", err)
	}
	return &Alertmanager{client: c}, nil
}

// Active는 지금 유효한 음소거다. 필수 필드가 없는 응답은 일부만 읽지 않고 실패로 본다.
func (a *Alertmanager) Active(ctx context.Context) ([]Silence, error) {
	body, err := a.client.Get(ctx, url.Values{"active": {"true"}, "pending": {"false"}, "expired": {"false"}},
		"api", "v2", "silences")
	if err != nil {
		return nil, err
	}
	bad := &backend.Error{Reason: backend.ReasonBadResponse}
	var res []struct {
		ID       string    `json:"id"`
		StartsAt time.Time `json:"startsAt"`
		EndsAt   time.Time `json:"endsAt"`
		Matchers []struct {
			Name    string  `json:"name"`
			Value   *string `json:"value"`
			IsRegex bool    `json:"isRegex"`
			IsEqual *bool   `json:"isEqual"`
		} `json:"matchers"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, bad
	}
	out := make([]Silence, 0, len(res))
	for _, r := range res {
		if r.ID == "" || r.StartsAt.IsZero() || r.EndsAt.IsZero() || len(r.Matchers) == 0 {
			return nil, bad
		}
		s := Silence{ID: r.ID, StartsAt: r.StartsAt, EndsAt: r.EndsAt}
		for _, m := range r.Matchers {
			if m.Name == "" || m.Value == nil {
				return nil, bad
			}
			s.Matchers = append(s.Matchers, Matcher{Name: m.Name, Value: *m.Value, IsRegex: m.IsRegex,
				IsEqual: m.IsEqual == nil || *m.IsEqual})
		}
		out = append(out, s)
	}
	return out, nil
}
