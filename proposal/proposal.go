// Package proposal은 사람 승인을 받아야 하는 액션 제안 문서를 만들고 파일로 낸다.
// 실행하지 않는다. 계약은 docs/design/v0.2.md의 #9 절에 있다.
package proposal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

const (
	schema      = "ops-board.action_proposal.v1"
	requestedBy = "bot:ops-board"
)

// Document는 액션 제안 하나다.
type Document struct {
	Schema       string       `json:"schema"`
	ID           string       `json:"id"` // 액션, 버전, 대상, UTC 날짜의 SHA-256
	ActionType   string       `json:"action_type"`
	Version      string       `json:"action_type_version"`
	RequestedBy  string       `json:"requested_by"`
	OnBehalfOf   string       `json:"on_behalf_of,omitempty"` // person:<id>
	Params       any          `json:"params"`                 // MuteParams, IssueParams, BlockParams
	Reason       string       `json:"reason"`
	EvidenceRefs []string     `json:"evidence_refs"`
	Attachments  []Attachment `json:"attachments"` // 없으면 []
	CreatedAt    string       `json:"created_at"`
}

// Attachment는 문서와 함께 내는 파일이다. Bytes는 문서에 넣지 않는다.
type Attachment struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
	Bytes  []byte `json:"-"`
}

// Submitter는 제안을 낸다. 같은 ID를 다시 받아도 제안은 하나다.
type Submitter interface {
	Submit(ctx context.Context, d Document) error
}

// newDocument는 하루에 액션과 대상마다 ID가 하나인 문서다.
func newDocument(actionType, version, target string, now time.Time) Document {
	sum := sha256.Sum256([]byte(strings.Join([]string{actionType, version, target, now.UTC().Format(time.DateOnly)}, "\x00")))
	return Document{Schema: schema, ID: hex.EncodeToString(sum[:]), ActionType: actionType, Version: version,
		RequestedBy: requestedBy, EvidenceRefs: []string{}, Attachments: []Attachment{},
		CreatedAt: now.UTC().Format(time.RFC3339)}
}
