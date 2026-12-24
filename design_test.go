package opsboard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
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

// matching은 문서에서 조건에 맞는 줄을 돌려준다.
func matching(t *testing.T, path string, re *regexp.Regexp) [][]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	found := re.FindAllStringSubmatch(string(b), -1)
	if len(found) == 0 {
		t.Fatalf("%s에서 %s에 맞는 줄을 찾지 못함", path, re)
	}
	return found
}

func quotedNames(s string) []string {
	var out []string
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return out
}

func parseSources(t *testing.T, dir string) []*ast.File {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	return files
}

// v0.2의 Notice.Kind 주석은 alert의 Kind 상수 전부다.
func TestDesignNoticeKinds(t *testing.T) {
	var want []string
	for _, file := range parseSources(t, "alert") {
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, name := range spec.Names {
				if !strings.HasPrefix(name.Name, "Kind") || i >= len(spec.Values) {
					continue
				}
				if l, ok := spec.Values[i].(*ast.BasicLit); ok {
					v, err := strconv.Unquote(l.Value)
					if err != nil {
						t.Fatal(err)
					}
					want = append(want, v)
				}
			}
			return true
		})
	}
	line := matching(t, "docs/design/v0.2.md", regexp.MustCompile(`(?m)^\tKind +string // (.+)$`))[0][1]
	got := strings.Split(regexp.MustCompile(`\([^)]*\)`).ReplaceAllString(line, ""), ", ")
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("문서의 kind %v, 코드 %v", got, want)
	}
}

// v0.1의 "실행 중에 2를 내고 span을 남기는 명령"은 recorded에 넘긴 작업에서 exitUsage에 닿는 명령이다.
func TestDesignExitUsageSpanCommands(t *testing.T) {
	funcs := map[string]*ast.FuncDecl{}
	for _, file := range parseSources(t, "cmd/opsboard") {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				funcs[fn.Name.Name] = fn
			}
		}
	}
	var reaches func(n ast.Node, seen map[string]bool) bool
	reaches = func(n ast.Node, seen map[string]bool) bool {
		found := false
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				found = found || n.Name == "exitUsage"
			case *ast.CallExpr:
				// 호출만 따라간다. state처럼 함수와 이름이 같은 변수가 있다.
				if id, ok := n.Fun.(*ast.Ident); ok && funcs[id.Name] != nil && !seen[id.Name] {
					seen[id.Name] = true
					found = found || reaches(funcs[id.Name].Body, seen)
				}
			}
			return !found
		})
		return found
	}
	var want []string
	for _, fn := range funcs {
		var command string
		var job ast.Expr
		ast.Inspect(fn, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch f := call.Fun.(type) {
			case *ast.Ident:
				if f.Name == "recorded" {
					job = call.Args[len(call.Args)-1]
				}
			case *ast.SelectorExpr:
				if f.Sel.Name != "run" || len(call.Args) != 1 {
					return true
				}
				if l, ok := call.Args[0].(*ast.BasicLit); ok {
					name, err := strconv.Unquote(l.Value)
					if err != nil {
						t.Fatal(err)
					}
					command = name
				}
			}
			return true
		})
		if job != nil && reaches(job, map[string]bool{}) {
			// 실행 기록의 이름은 propose-issue, 명령은 propose issue다.
			want = append(want, strings.Replace(command, "propose-", "propose ", 1))
		}
	}
	slices.Sort(want)
	line := matching(t, "docs/design/v0.1.md", regexp.MustCompile(`실행 중에 2를 내고 span을 남기는 명령은 ([^.]+)\.`))[0][1]
	if got := quotedNames(line); !slices.Equal(got, want) {
		t.Errorf("문서의 명령 %v, 코드 %v", got, want)
	}
}

// v0.1의 의존 방향 목록은 go list의 저장소 안 import와 같다.
func TestDesignDependencies(t *testing.T) {
	const module = "github.com/bot-loop/ops-board/"
	out, err := exec.CommandContext(t.Context(), "go", "list", "-f", `{{.ImportPath}} {{join .Imports " "}}`, "./...").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		var imports []string
		for _, path := range fields[1:] {
			if name, ok := strings.CutPrefix(path, module); ok {
				imports = append(imports, name)
			}
		}
		if len(imports) > 0 {
			slices.Sort(imports)
			want[strings.TrimPrefix(fields[0], module)] = imports
		}
	}
	got := map[string][]string{}
	for _, m := range matching(t, "docs/design/v0.1.md", regexp.MustCompile("(?m)^  - `([^`]+)` → (.+)$")) {
		got[m[1]] = quotedNames(m[2])
	}
	for _, pkg := range slices.Sorted(maps.Keys(want)) {
		if !slices.Equal(got[pkg], want[pkg]) {
			t.Errorf("%s: 문서 %v, 코드 %v", pkg, got[pkg], want[pkg])
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[pkg]; !ok {
			t.Errorf("%s: 저장소 안 import가 없는데 문서에 있음", pkg)
		}
	}
}

// v0.2와 v0.3의 의존 방향은 일부만 적는다. 화살표마다 대상을 이름으로 적고, 적은 방향은 v0.1의 전체 목록에 있다.
func TestDesignPartialDependencies(t *testing.T) {
	all := map[string][]string{}
	for _, m := range matching(t, "docs/design/v0.1.md", regexp.MustCompile("(?m)^  - `([^`]+)` → (.+)$")) {
		all[m[1]] = quotedNames(m[2])
	}
	arrow := regexp.MustCompile("^`([^`]+)` → (`[^`]+`(?:\\([^)]*\\))?(?:, `[^`]+`(?:\\([^)]*\\))?)*)$")
	for _, doc := range []string{"docs/design/v0.2.md", "docs/design/v0.3.md"} {
		line := matching(t, doc, regexp.MustCompile(`(?m)^- 의존 방향: (.+)$`))[0][1]
		checked := 0
		for clause := range strings.SplitSeq(line, ". ") {
			if !strings.Contains(clause, "→") {
				continue
			}
			checked++
			m := arrow.FindStringSubmatch(clause)
			if m == nil {
				t.Errorf("%s: 대상을 패키지 이름으로 적지 않음: %s", doc, clause)
				continue
			}
			for _, name := range quotedNames(m[2]) {
				if !slices.Contains(all[m[1]], name) {
					t.Errorf("%s: %s → %s는 v0.1 목록에 없음", doc, m[1], name)
				}
			}
		}
		if checked == 0 {
			t.Errorf("%s: 의존 방향이 없음", doc)
		}
	}
}
