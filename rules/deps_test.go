package rules

import (
	"go/build"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// 설계 문서의 「의존 방향」에 적은 rules의 import 대상과 실제 import가 같아야 한다.
func TestDependenciesMatchDesign(t *testing.T) {
	list := regexp.MustCompile("`rules` → (`[^`]+`(?:, `[^`]+`)*)")
	name := regexp.MustCompile("`([^`]+)`")
	var documented []string
	for _, doc := range []string{"../docs/design/v0.1.md", "../docs/design/v0.2.md", "../docs/design/v0.3.md"} {
		b, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(b)) {
			if !strings.HasPrefix(line, "- 의존 방향:") {
				continue
			}
			for _, m := range list.FindAllStringSubmatch(line, -1) {
				for _, n := range name.FindAllStringSubmatch(m[1], -1) {
					documented = append(documented, n[1])
				}
			}
		}
	}
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	var imported []string
	for _, path := range pkg.Imports {
		if rest, ok := strings.CutPrefix(path, "github.com/bot-loop/ops-board/"); ok {
			imported = append(imported, rest)
		}
	}
	slices.Sort(documented)
	documented = slices.Compact(documented)
	slices.Sort(imported)
	if !slices.Equal(documented, imported) {
		t.Errorf("문서 %v, 실제 %v", documented, imported)
	}
}
