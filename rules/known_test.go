package rules

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var knownNow = time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)

func knownDoc(asOf, endpoints string) string {
	return `{"schema":"ops-board.known_issues.v1","as_of":"` + asOf + `","endpoints":` + endpoints + `}`
}

func TestLoadKnown(t *testing.T) {
	k, err := LoadKnown(strings.NewReader(knownDoc("2026-12-22T00:10:00Z",
		`[{"id":"endpoint:catalog/GET /items/{id}","ref":"proposal:01HX"}]`)+"\n"), knownNow)
	if err != nil || k.Refs["endpoint:catalog/GET /items/{id}"] != "proposal:01HX" || len(k.Refs) != 1 {
		t.Fatalf("known = %+v, err = %v", k, err)
	}
	// 정확히 24시간 전은 받는다
	if _, err := LoadKnown(strings.NewReader(knownDoc("2026-12-21T00:30:00Z", `[]`)), knownNow); err != nil {
		t.Fatal(err)
	}
}

func TestLoadKnownRejects(t *testing.T) {
	const at = "2026-12-22T00:10:00Z"
	cases := map[string]string{
		"stale":          knownDoc("2026-12-21T00:29:59Z", `[]`),
		"future":         knownDoc("2026-12-22T00:30:01Z", `[]`),
		"no_as_of":       `{"schema":"ops-board.known_issues.v1","endpoints":[]}`,
		"schema":         `{"schema":"v0","as_of":"` + at + `","endpoints":[]}`,
		"no_endpoints":   `{"schema":"ops-board.known_issues.v1","as_of":"` + at + `"}`,
		"null_endpoints": knownDoc(at, `null`),
		"null":           `null`,
		"empty":          ``,
		"unknown_field":  knownDoc(at, `[{"id":"endpoint:a/GET /","ref":"r","x":1}]`),
		"bad_id":         knownDoc(at, `[{"id":"a/GET /","ref":"r"}]`),
		"no_ref":         knownDoc(at, `[{"id":"endpoint:a/GET /"}]`),
		"trailing":       knownDoc(at, `[]`) + `{}`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadKnown(strings.NewReader(doc), knownNow); !errors.Is(err, ErrBadKnown) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
