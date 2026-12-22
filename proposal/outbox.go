package proposal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// fileMode는 문서와 첨부의 권한이다. 받는 쪽 계정은 Dir의 그룹에 들어 읽는다.
const fileMode fs.FileMode = 0o640

// Outbox는 제안을 Dir의 파일로 낸다.
type Outbox struct{ Dir string }

var _ Submitter = Outbox{}

// Submit은 첨부를 먼저 쓰고 <ID>.json을 마지막에 쓴다. 문서가 있으면 첨부도 있다.
// 같은 ID의 문서가 있으면 덮지 않는다.
func (o Outbox) Submit(ctx context.Context, d Document) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path := filepath.Join(o.Dir, d.ID+".json")
	switch _, err := os.Stat(path); {
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("proposal: 문서 확인: %w", err)
	}
	body, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("proposal: 문서 만들기: %w", err)
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return fmt.Errorf("proposal: 폴더 만들기: %w", err)
	}
	for _, a := range d.Attachments {
		if err := writeFile(filepath.Join(o.Dir, d.ID+"."+a.Name), a.Bytes); err != nil {
			return err
		}
	}
	return writeFile(path, append(body, '\n'))
}

// writeFile은 임시 파일에 쓰고 이름을 바꿔 반쯤 쓴 파일이 보이지 않게 한다.
func writeFile(path string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("proposal: 임시 파일: %w", err)
	}
	defer func() {
		if err != nil {
			// Close를 이미 했으면 두 번째 Close 오류는 버린다. 원래 오류가 먼저다.
			_ = tmp.Close()
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	// CreateTemp의 권한은 0600이라 이름을 바꾸기 전에 직접 정한다.
	if err := tmp.Chmod(fileMode); err != nil {
		return fmt.Errorf("proposal: 권한: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("proposal: 쓰기: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("proposal: 쓰기: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("proposal: 쓰기: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("proposal: 이름 바꾸기: %w", err)
	}
	return nil
}
