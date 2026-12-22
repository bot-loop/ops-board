package export

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	filePrefix = "endpoint-window.v1."
	fileSuffix = ".jsonl"
	fileStamp  = "20060102T150405Z"
)

// FileName은 내보내기 파일 이름이다. to는 정시다.
func FileName(to time.Time) string {
	return filePrefix + to.UTC().Format(fileStamp) + fileSuffix
}

// PruneFiles는 FileName 형식이고 to가 before보다 이른 파일을 지운다. keep은 지우지 않는 파일 이름이다.
func PruneFiles(dir string, before time.Time, keep string) (removed int, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("export: 정리할 디렉터리 읽기: %w", err)
	}
	for _, e := range entries {
		to, ok := fileTime(e.Name())
		if !ok || !e.Type().IsRegular() || e.Name() == keep || !to.Before(before) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return removed, fmt.Errorf("export: 옛 파일 지우기: %w", err)
		}
		removed++
	}
	return removed, nil
}

// fileTime은 FileName이 만드는 이름에서만 to를 돌려준다.
func fileTime(name string) (time.Time, bool) {
	s, hasPrefix := strings.CutPrefix(name, filePrefix)
	s, hasSuffix := strings.CutSuffix(s, fileSuffix)
	to, err := time.Parse(fileStamp, s)
	// time.Parse는 소수 초도 받으므로 다시 만든 이름과 대조한다.
	if !hasPrefix || !hasSuffix || err != nil || FileName(to) != name || !to.Equal(to.Truncate(time.Hour)) {
		return time.Time{}, false
	}
	return to, true
}
