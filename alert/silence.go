package alert

import (
	"context"
	"regexp"
	"slices"
	"time"
)

// KindMuted는 음소거가 유효해 내지 않은 알림이다.
const KindMuted = "muted"

// KindMuteExpired는 음소거로 내지 않았던 알림이 만료 뒤에도 열려 있는 것이다.
const KindMuteExpired = "mute_expired"

// Matcher는 Alertmanager 매처 하나다.
type Matcher struct {
	Name, Value      string
	IsRegex, IsEqual bool
}

// Silence는 음소거 하나다.
type Silence struct {
	ID               string
	Matchers         []Matcher
	StartsAt, EndsAt time.Time
}

// Silences는 음소거를 읽는다. *Alertmanager가 만족한다.
type Silences interface {
	Active(ctx context.Context) ([]Silence, error)
}

// Muted는 n을 지금 막는 음소거의 id다. 지금 심각도를 넣은 라벨에 모든 매처가 맞아야 하고,
// 심각도가 오른 발생은 오른 뒤에 시작한 음소거만 막는다.
func Muted(n Notice, silences []Silence, now time.Time) (silenceID string, ok bool) {
	labels := Labels(n.Occurrence)
	for _, s := range silences {
		if now.Before(s.StartsAt) || !now.Before(s.EndsAt) {
			continue
		}
		if !n.EscalatedAt.IsZero() && !s.StartsAt.After(n.EscalatedAt) {
			continue
		}
		if len(s.Matchers) > 0 && !slices.ContainsFunc(s.Matchers, func(m Matcher) bool { return !m.matches(labels) }) {
			return s.ID, true
		}
	}
	return "", false
}

// matches는 Alertmanager와 같게 없는 라벨을 빈 문자열로 보고 정규식을 전체 일치로 묶는다.
// 해석하지 못하는 정규식은 맞지 않는 것으로 본다. 알림이 나가는 쪽이다.
func (m Matcher) matches(labels map[string]string) bool {
	value := labels[m.Name]
	if !m.IsRegex {
		return (value == m.Value) == m.IsEqual
	}
	re, err := regexp.Compile("^(?:" + m.Value + ")$")
	if err != nil {
		return false
	}
	return re.MatchString(value) == m.IsEqual
}
