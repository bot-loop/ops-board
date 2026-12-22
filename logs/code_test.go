package logs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const retry = "retry gave up after * attempts"

func write(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func locate(t *testing.T, root string, templates ...string) []Location {
	t.Helper()
	got, err := Locate(t.Context(), root, templates)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLocateReturnsOnlyPathAndLine(t *testing.T) {
	root := t.TempDir()
	write(t, root, "pkg/a.go", "package a\nvar secret = 1\nlog(\"retry gave up after %d\") // secret\ntwice here x\ntwice here x\n")
	got := locate(t, root, retry, "twice here x", "nowhere to be found", "short * x")
	body, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"status":"found","path":"pkg/a.go","line":3}` || strings.Contains(string(body), "secret") {
		t.Errorf("found: %s", body)
	}
	if got[1] != (Location{Status: CodeAmbiguous, Matches: 2}) {
		t.Errorf("ambiguous: %+v", got[1])
	}
	if got[2].Status != CodeNotFound || got[3].Status != CodeNotChecked {
		t.Errorf("%+v %+v", got[2], got[3])
	}
}

func TestLocateSkipsSymlink(t *testing.T) {
	outside, root := t.TempDir(), t.TempDir()
	write(t, outside, "a.go", "retry gave up after %d\n")
	for name, target := range map[string]string{"file.go": filepath.Join(outside, "a.go"), "dir": outside} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if got := locate(t, root, retry); got[0].Status != CodeNotFound {
		t.Errorf("%+v", got[0])
	}
}

func TestLocateSkipsExcludedFiles(t *testing.T) {
	root := t.TempDir()
	const hit = "retry gave up after %d\n"
	for _, name := range []string{".git/a", "vendor/a.go", "node_modules/a.js"} {
		write(t, root, name, hit)
	}
	write(t, root, "bin", hit+"\x00")
	write(t, root, "big", hit+strings.Repeat("a", maxSourceBytes))
	if got := locate(t, root, retry); got[0].Status != CodeNotFound {
		t.Errorf("%+v", got[0])
	}
}
