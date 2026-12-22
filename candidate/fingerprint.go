// Package candidate는 규칙이 고른 후보를 지문으로 묶고 상태를 SQLite에 저장한다.
// 계약은 docs/design/v0.1.md의 #4 절에 있다.
package candidate

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/bot-loop/ops-board/sketch"
)

const fingerprintPrefix = "ops-board.candidate.v1"

// Fingerprint는 규칙 id와 키의 SHA-256이다. 규칙 버전과 문턱값은 넣지 않는다.
// 서비스와 라우트가 제어 문자를 거부하므로 NUL로 이으면 경계가 겹치지 않는다.
func Fingerprint(ruleID string, k sketch.Key) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{fingerprintPrefix, ruleID, k.Service, k.Method, k.Route}, "\x00")))
	return hex.EncodeToString(sum[:])
}
