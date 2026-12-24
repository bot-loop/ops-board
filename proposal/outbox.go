package proposal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// fileMode는 문서와 첨부의 권한이다. 받는 쪽 계정은 Dir의 그룹에 들어 읽는다.
const fileMode fs.FileMode = 0o640

// Outbox는 제안을 Dir의 파일로 낸다.
type Outbox struct{ Dir string }

var _ Submitter = Outbox{}

// Submit은 Prepare와 Commit을 잇는다.
func (o Outbox) Submit(ctx context.Context, d Document) error {
	p, err := o.Prepare(ctx, d)
	if err != nil {
		return err
	}
	return p.Commit()
}

// Pending은 임시 파일까지 쓴 제안이다. Commit이나 Discard 가운데 하나를 한 번 부른다. 빈 값은 할 일이 없다.
type Pending struct{ files []pendingFile }

type pendingFile struct{ tmp, path string }

// Prepare는 첨부와 문서를 Dir의 임시 파일로 쓴다. 받는 쪽이 보는 이름은 Commit에서 생긴다.
// 같은 ID의 문서가 있으면 덮지 않도록 빈 Pending을 돌려준다.
func (o Outbox) Prepare(ctx context.Context, d Document) (Pending, error) {
	if err := ctx.Err(); err != nil {
		return Pending{}, err
	}
	switch _, err := os.Stat(filepath.Join(o.Dir, d.ID+".json")); {
	case err == nil:
		return Pending{}, nil
	case !errors.Is(err, fs.ErrNotExist):
		return Pending{}, fmt.Errorf("proposal: 문서 확인: %w", err)
	}
	body, err := json.Marshal(d)
	if err != nil {
		return Pending{}, fmt.Errorf("proposal: 문서 만들기: %w", err)
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return Pending{}, fmt.Errorf("proposal: 폴더 만들기: %w", err)
	}
	var p Pending
	// 문서를 마지막에 두어 Commit이 첨부부터 내게 한다.
	for _, f := range append(slices.Clone(d.Attachments), Attachment{Name: "json", Bytes: append(body, '\n')}) {
		path := filepath.Join(o.Dir, d.ID+"."+f.Name)
		tmp, err := writeTemp(filepath.Dir(path), f.Bytes)
		if err != nil {
			return Pending{}, errors.Join(err, p.Discard())
		}
		p.files = append(p.files, pendingFile{tmp: tmp, path: path})
	}
	return p, nil
}

// Commit은 이름을 바꿔 첨부를 먼저, <ID>.json을 마지막에 낸다. 문서가 있으면 첨부도 있다.
func (p Pending) Commit() error {
	for i, f := range p.files {
		if err := os.Rename(f.tmp, f.path); err != nil {
			return errors.Join(fmt.Errorf("proposal: 이름 바꾸기: %w", err), Pending{p.files[i:]}.Discard())
		}
	}
	return nil
}

// Discard는 임시 파일을 지운다.
func (p Pending) Discard() error {
	var errs []error
	for _, f := range p.files {
		errs = append(errs, os.Remove(f.tmp))
	}
	return errors.Join(errs...)
}

// writeTemp는 dir에 임시 파일을 쓰고 그 경로를 돌려준다. 실패하면 파일을 남기지 않는다.
func writeTemp(dir string, data []byte) (name string, err error) {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", fmt.Errorf("proposal: 임시 파일: %w", err)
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
		return "", fmt.Errorf("proposal: 권한: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return "", fmt.Errorf("proposal: 쓰기: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("proposal: 쓰기: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("proposal: 쓰기: %w", err)
	}
	return tmp.Name(), nil
}
