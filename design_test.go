package opsboard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// design은 v0.3 설계 문서를 줄마다 백틱 안의 값으로 나눠 돌려준다.
// 괄호로 바로 감싼 `/…`는 하위 테스트가 아니라 URL 경로라 뺀다.
func design(t *testing.T) [][]string {
	t.Helper()
	b, err := os.ReadFile("docs/design/v0.3.md")
	if err != nil {
		t.Fatal(err)
	}
	quoted := regexp.MustCompile("(\\(?)`([^`]+)`")
	var lines [][]string
	for line := range strings.Lines(string(b)) {
		var tokens []string
		for _, m := range quoted.FindAllStringSubmatch(line, -1) {
			if m[1] == "(" && strings.HasPrefix(m[2], "/") {
				continue
			}
			tokens = append(tokens, m[2])
		}
		lines = append(lines, tokens)
	}
	return lines
}

// testLiterals는 테스트 함수 이름마다 본문의 문자열 리터럴을 모은다. 하위 테스트 이름이 여기에 있다.
func testLiterals(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			literals := out[fn.Name.Name]
			ast.Inspect(fn, func(n ast.Node) bool {
				if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
					if s, err := strconv.Unquote(l.Value); err == nil {
						literals = append(literals, s)
					}
				}
				return true
			})
			out[fn.Name.Name] = literals
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// hasSubtest는 이름이 리터럴 그대로이거나 "hops_"처럼 `_`로 끝나는 리터럴에 번호를 붙인 것인지 본다.
func hasSubtest(literals []string, sub string) bool {
	return slices.ContainsFunc(literals, func(l string) bool {
		number, ok := strings.CutPrefix(sub, l)
		if l == sub {
			return true
		}
		_, err := strconv.Atoi(number)
		return ok && strings.HasSuffix(l, "_") && err == nil
	})
}

// 문서의 테스트 이름은 go test -run에 그대로 넣을 수 있어야 한다. `/이름`은 같은 줄 앞 테스트의 하위 테스트다.
func TestDesignTestNamesExist(t *testing.T) {
	name := regexp.MustCompile(`^((?:Test|Fuzz)[A-Za-z0-9_]*)?(?:/([a-z0-9_]+))?$`)
	tests := testLiterals(t)
	checked := 0
	for i, tokens := range design(t) {
		parent := ""
		for _, tok := range tokens {
			m := name.FindStringSubmatch(tok)
			if m == nil {
				continue
			}
			if m[1] != "" {
				parent = m[1]
			}
			// 테스트 이름이 앞에 없는 `/login` 같은 값은 URL 경로다.
			if parent == "" {
				continue
			}
			checked++
			literals, ok := tests[parent]
			if !ok || (m[2] != "" && !hasSubtest(literals, m[2])) {
				t.Errorf("%d행: %s에 해당하는 테스트가 없음", i+1, tok)
			}
		}
	}
	if checked == 0 {
		t.Fatal("문서에서 테스트 이름을 찾지 못함")
	}
}

// 문서의 파일 경로는 저장소에 있어야 한다. out/ 아래는 명령이 실행 때 만드는 곳이라 뺀다.
func TestDesignFilePathsExist(t *testing.T) {
	path := regexp.MustCompile(`^[A-Za-z.][A-Za-z0-9_.\-]*(/[A-Za-z0-9_.\-]+)*(/|\.(go|yaml|sql|md|json|yml))$`)
	checked := 0
	for i, tokens := range design(t) {
		for _, tok := range tokens {
			if !path.MatchString(tok) || strings.HasPrefix(tok, "out/") {
				continue
			}
			checked++
			if _, err := os.Stat(tok); err != nil {
				t.Errorf("%d행: %v", i+1, err)
			}
		}
	}
	if checked == 0 {
		t.Fatal("문서에서 파일 경로를 찾지 못함")
	}
}
