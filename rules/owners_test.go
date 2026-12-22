package rules

import (
	"errors"
	"os"
	"strings"
	"testing"
)

const ownersHead = "schema: ops-board.cache_owners.v1\nowners:\n"

func TestLoadOwners(t *testing.T) {
	f, err := os.Open("cache-owners.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	o, err := LoadOwners(f)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := o.Find("demo-shop", "item:")
	if !ok || got.Repository != "bot-loop/ops-board" || got.Path != "local/demo" {
		t.Fatal(got, ok)
	}
	// 정확히 같은 줄만 찾는다.
	for _, miss := range [][2]string{{"demo-shop", "item"}, {"demo-shop", "item:x"}, {"shop", "item:"}} {
		if got, ok := o.Find(miss[0], miss[1]); ok {
			t.Errorf("%v: %+v", miss, got)
		}
	}
}

func TestLoadOwnersRejects(t *testing.T) {
	line := `  - {service: a, key_prefix: "k:", repository: o/r, path: p}` + "\n"
	for name, c := range map[string]string{
		"unknown_field":  ownersHead + `  - {service: a, key_prefix: "k:", repository: o/r, path: p, team: x}`,
		"duplicate_key":  ownersHead + line + strings.Replace(line, "o/r", "o/other", 1),
		"empty_value":    ownersHead + strings.Replace(line, "path: p", `path: ""`, 1),
		"missing_value":  ownersHead + strings.Replace(line, ", path: p", "", 1),
		"schema":         "schema: nope\nowners: []\n",
		"empty_document": "",
	} {
		if _, err := LoadOwners(strings.NewReader(c)); !errors.Is(err, ErrBadOwners) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
