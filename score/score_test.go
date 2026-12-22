package score

import (
	"os"
	"path/filepath"
	"testing"
)

func TestID(t *testing.T) {
	got := ID("helpful_reaction", "alert:f/1", "person:a")
	// printf 'helpful_reaction\0alert:f/1\0person:a' | shasum -a 256 의 앞 32자
	if got != "53145736b258cf1d9cca8d24cd180dc7" {
		t.Errorf("id = %s", got)
	}
	for name, other := range map[string]string{
		"name":    ID("issue_created", "alert:f/1", "person:a"),
		"subject": ID("helpful_reaction", "alert:f/2", "person:a"),
		"by":      ID("helpful_reaction", "alert:f/1", "person:b"),
	} {
		if other == got {
			t.Errorf("%s가 달라도 같은 id", name)
		}
	}
}

func TestAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out", "scores.jsonl")
	a := Score{ID: "1", Name: "helpful_reaction", DataType: "BOOLEAN", Value: 0, Subject: "alert:f/1", By: "person:a", At: "2026-12-22T00:00:00Z"}
	b := Score{ID: "2", Name: "p50_delta_ms", DataType: "NUMERIC", Value: -12.5, Subject: "candidate:f", At: "2026-12-22T00:00:00Z"}
	if err := Append(path, a); err != nil {
		t.Fatal(err)
	}
	if err := Append(path, b); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	want := `{"id":"1","name":"helpful_reaction","data_type":"BOOLEAN","value":0,"subject":"alert:f/1","by":"person:a","at":"2026-12-22T00:00:00Z"}
{"id":"2","name":"p50_delta_ms","data_type":"NUMERIC","value":-12.5,"subject":"candidate:f","at":"2026-12-22T00:00:00Z"}
`
	if err != nil || string(got) != want {
		t.Errorf("%s %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Error(info, err)
	}
	if err := Append(filepath.Join(path, "x"), a); err == nil {
		t.Error("파일 아래 경로에 씀")
	}
}
