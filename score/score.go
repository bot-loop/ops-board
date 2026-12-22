// Package score는 사람의 반응을 bot-record의 Score 한 줄로 만들어 JSON Lines 파일에 남긴다.
// 계약은 docs/design/v0.2.md의 #9 절에 있다.
package score

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Score는 대상 하나의 평가 하나다.
type Score struct {
	ID       string  `json:"id"`        // 이름과 대상에서 계산. 같은 대상이면 같은 값
	Name     string  `json:"name"`      // bot-record score 목록의 이름
	DataType string  `json:"data_type"` // BOOLEAN, NUMERIC
	Value    float64 `json:"value"`     // BOOLEAN은 0이나 1
	Subject  string  `json:"subject"`   // alert:<지문>/<발생 번호>, candidate:<지문>
	By       string  `json:"by,omitempty"`
	At       string  `json:"at"` // RFC 3339
}

// ID는 값과 시각이 바뀌어도 같은 평가가 같은 id를 갖게 한다.
func ID(name, subject, by string) string {
	sum := sha256.Sum256([]byte(name + "\x00" + subject + "\x00" + by))
	return hex.EncodeToString(sum[:16])
}

// Append는 s를 path 끝에 한 줄씩 붙인다. 사람 id가 들어 있어 새 파일은 0600이다.
func Append(path string, s ...Score) (err error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, one := range s {
		if err := enc.Encode(one); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	_, err = f.Write(buf.Bytes())
	return err
}
