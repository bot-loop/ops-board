package logs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	minSegmentBytes = 12
	maxSourceBytes  = 1 << 20
	maxSourceFiles  = 50000
)

// 코드 대조의 결과다.
const (
	CodeFound      = "found"
	CodeAmbiguous  = "ambiguous"
	CodeNotFound   = "not_found"
	CodeNotChecked = "not_checked"
)

var errTooManyFiles = errors.New("logs: 파일이 너무 많음")

// Location은 템플릿이 나온 코드 위치다. 소스 내용은 담지 않는다.
type Location struct {
	Status  string `json:"status"`
	Repo    string `json:"repo,omitempty"`
	Path    string `json:"path,omitempty"`    // 사본 안의 상대 경로. found에만
	Line    int    `json:"line,omitempty"`    // found에만
	Matches int    `json:"matches,omitempty"` // ambiguous에만
}

// segment는 *로 나눈 조각 가운데 가장 긴 것이다.
func segment(template string) string {
	longest := ""
	for _, part := range strings.Split(template, "*") {
		if len(part) > len(longest) {
			longest = part
		}
	}
	return longest
}

// Locate는 root 아래에서 템플릿마다 가장 긴 조각이 든 줄을 찾는다. 결과의 순서는 templates와 같다.
// 심볼릭 링크는 따라가지 않는다. root 자체가 링크인 것은 사람이 준 경로라 따라간다.
func Locate(ctx context.Context, root string, templates []string) ([]Location, error) {
	out := make([]Location, len(templates))
	needles := make([][]byte, len(templates))
	searching := false
	for i, t := range templates {
		out[i].Status = CodeNotChecked
		if s := segment(t); len(s) >= minSegmentBytes {
			out[i].Status, needles[i], searching = CodeNotFound, []byte(s), true
		}
	}
	if !searching {
		return out, nil
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("logs: 소스 경로: %w", err)
	}
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (d.Name() == ".git" || d.Name() == "vendor" || d.Name() == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		// 링크와 장치 파일은 일반 파일이 아니다.
		if !d.Type().IsRegular() || d.Name() == ".git" {
			return nil
		}
		if files++; files > maxSourceFiles {
			return errTooManyFiles
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxSourceBytes {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for i, needle := range needles {
			if needle != nil {
				match(&out[i], data, needle, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	if errors.Is(err, errTooManyFiles) {
		// 다 보지 못한 결과는 한 곳인지 여러 곳인지 알 수 없다.
		for i := range out {
			out[i] = Location{Status: CodeNotChecked}
		}
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("logs: 소스 읽기: %w", err)
	}
	return out, nil
}

// match는 needle이 든 줄마다 센다. 두 줄 이상이면 위치를 버리고 수만 남긴다.
func match(l *Location, data, needle []byte, path string) {
	line := 0
	for text := range bytes.Lines(data) {
		line++
		if !bytes.Contains(text, needle) {
			continue
		}
		switch l.Status {
		case CodeNotFound:
			l.Status, l.Path, l.Line = CodeFound, path, line
		case CodeFound:
			l.Status, l.Path, l.Line, l.Matches = CodeAmbiguous, "", 0, 2
		default:
			l.Matches++
		}
	}
}
