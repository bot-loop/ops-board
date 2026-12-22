package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
	"unicode"
)

const (
	issuesSchema = "ops-board.issues.v1"
	maxIssueText = 200 // ref와 dedupe_key의 바이트 수
)

// ErrBadIssues는 쓸 수 없는 이슈 목록 파일이다.
var ErrBadIssues = errors.New("rules: 쓸 수 없는 issues 파일")

// Issue는 이슈 하나다. ClosedAt이 zero면 열려 있다.
type Issue struct {
	Ref, DedupeKey      string // DedupeKey는 후보 지문
	CreatedAt, ClosedAt time.Time
}

// Issues는 다른 곳에서 만든 이슈 목록이다. 이 저장소는 이슈 추적기를 읽지 않는다.
type Issues struct {
	AsOf time.Time
	List []Issue
}

// LoadIssues는 ops-board.issues.v1 파일을 읽는다. as_of가 보고 주를 덮는지는 읽는 쪽이 본다.
func LoadIssues(r io.Reader) (Issues, error) {
	var f struct {
		Schema string    `json:"schema"`
		AsOf   time.Time `json:"as_of"`
		Issues []struct {
			Ref       string    `json:"ref"`
			DedupeKey string    `json:"dedupe_key"`
			CreatedAt time.Time `json:"created_at"`
			ClosedAt  time.Time `json:"closed_at"`
		} `json:"issues"`
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Issues{}, fmt.Errorf("%w: %w", ErrBadIssues, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Issues{}, fmt.Errorf("%w: JSON 값 뒤에 다른 내용이 있음", ErrBadIssues)
	}
	switch {
	case f.Schema != issuesSchema:
		return Issues{}, fmt.Errorf("%w: schema %q", ErrBadIssues, f.Schema)
	case f.AsOf.IsZero():
		return Issues{}, fmt.Errorf("%w: as_of 없음", ErrBadIssues)
	// 빠졌거나 null인 목록을 "이슈 없음"으로 읽지 않는다.
	case f.Issues == nil:
		return Issues{}, fmt.Errorf("%w: issues 없음", ErrBadIssues)
	}
	out := Issues{AsOf: f.AsOf, List: make([]Issue, 0, len(f.Issues))}
	bad := func(v string) bool {
		return v == "" || len(v) > maxIssueText || slices.ContainsFunc([]rune(v), unicode.IsControl)
	}
	for i, e := range f.Issues {
		if bad(e.Ref) || bad(e.DedupeKey) || e.CreatedAt.IsZero() || !e.ClosedAt.IsZero() && e.ClosedAt.Before(e.CreatedAt) {
			return Issues{}, fmt.Errorf("%w: issues[%d]의 ref, dedupe_key, created_at, closed_at", ErrBadIssues, i)
		}
		out.List = append(out.List, Issue{Ref: e.Ref, DedupeKey: e.DedupeKey, CreatedAt: e.CreatedAt, ClosedAt: e.ClosedAt})
	}
	return out, nil
}
