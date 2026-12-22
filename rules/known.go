package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	knownSchema = "ops-board.known_issues.v1"
	maxKnownAge = 24 * time.Hour
)

// Known은 이미 create_issue 제안이나 열린 이슈가 있는 엔드포인트다.
type Known struct {
	AsOf time.Time
	Refs map[string]string // 엔드포인트 ID → 제안 또는 이슈 참조
}

// LoadKnown은 ontology 저장된 질의의 결과 파일을 읽는다.
// 형식 오류, now보다 24시간 넘게 오래된 as_of, 미래 as_of는 ErrBadKnown이다.
func LoadKnown(r io.Reader, now time.Time) (Known, error) {
	var f struct {
		Schema    string    `json:"schema"`
		AsOf      time.Time `json:"as_of"`
		Endpoints []struct {
			ID  string `json:"id"`
			Ref string `json:"ref"`
		} `json:"endpoints"`
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Known{}, fmt.Errorf("%w: %w", ErrBadKnown, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Known{}, fmt.Errorf("%w: JSON 값 뒤에 다른 내용이 있음", ErrBadKnown)
	}
	switch {
	case f.Schema != knownSchema:
		return Known{}, fmt.Errorf("%w: schema %q", ErrBadKnown, f.Schema)
	case f.AsOf.IsZero():
		return Known{}, fmt.Errorf("%w: as_of 없음", ErrBadKnown)
	case f.AsOf.After(now):
		return Known{}, fmt.Errorf("%w: as_of %s가 미래", ErrBadKnown, f.AsOf.Format(time.RFC3339))
	case now.Sub(f.AsOf) > maxKnownAge:
		return Known{}, fmt.Errorf("%w: as_of %s가 %s보다 오래됨", ErrBadKnown, f.AsOf.Format(time.RFC3339), maxKnownAge)
	// 빠졌거나 null인 목록을 "확인했는데 0건"으로 읽지 않는다.
	case f.Endpoints == nil:
		return Known{}, fmt.Errorf("%w: endpoints 없음", ErrBadKnown)
	}
	k := Known{AsOf: f.AsOf, Refs: map[string]string{}}
	for i, e := range f.Endpoints {
		if !strings.HasPrefix(e.ID, "endpoint:") || e.Ref == "" {
			return Known{}, fmt.Errorf("%w: endpoints[%d]의 id나 ref", ErrBadKnown, i)
		}
		k.Refs[e.ID] = e.Ref
	}
	return k, nil
}
