package export

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// touch는 dir에 빈 파일들을 만든다.
func touch(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func listed(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestFileName(t *testing.T) {
	kst := time.FixedZone("KST", 9*3600)
	if got := FileName(at(4, 0).In(kst)); got != "endpoint-window.v1.20261221T040000Z.jsonl" {
		t.Fatal(got)
	}
}

func TestPruneFilesRemovesOld(t *testing.T) {
	dir := t.TempDir()
	touch(t, dir, FileName(at(1, 0)), FileName(at(2, 0)), FileName(at(3, 0)))
	// to가 before와 같은 파일은 남긴다.
	n, err := PruneFiles(dir, at(2, 0), "")
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if got, want := listed(t, dir), []string{FileName(at(2, 0)), FileName(at(3, 0))}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestPruneFilesKeepsOtherNames(t *testing.T) {
	dir := t.TempDir()
	others := []string{
		".endpoint-window.v1.20261221T010000Z.jsonl.tmp-1",
		"endpoint-window.v1.20261221T010000Z.jsonl.bak",
		"endpoint-window.v1.20261221T013000Z.jsonl",
		"endpoint-window.v1.20261221T010000.5Z.jsonl",
		"endpoint-window.v1.20261221T010000.0Z.jsonl",
		"endpoint-window.v2.20261221T010000Z.jsonl",
		"20261221T010000Z.jsonl",
		"endpoint-window.v1.20261221T010000Z",
		"notes.txt",
	}
	touch(t, dir, others...)
	// 이름 형식이 맞아도 디렉터리는 지우지 않는다.
	sub := FileName(at(0, 0))
	if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
		t.Fatal(err)
	}
	n, err := PruneFiles(dir, at(12, 0), "")
	if err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if got := listed(t, dir); len(got) != len(others)+1 {
		t.Fatal(got)
	}
}

func TestPruneFilesKeepsLatest(t *testing.T) {
	dir := t.TempDir()
	keep := FileName(at(1, 0))
	touch(t, dir, FileName(at(0, 0)), keep)
	n, err := PruneFiles(dir, at(12, 0), keep)
	if err != nil || n != 1 || !slices.Equal(listed(t, dir), []string{keep}) {
		t.Fatal(n, err, listed(t, dir))
	}
}

func TestPruneFilesMissingDir(t *testing.T) {
	if _, err := PruneFiles(filepath.Join(t.TempDir(), "none"), at(0, 0), ""); err == nil {
		t.Fatal("없는 디렉터리를 성공으로 냄")
	}
}
