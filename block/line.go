// Package block은 게이트웨이 접근 로그를 해석하고 클라이언트 IP를 정한다.
// 로그의 문자열은 공격자가 정하는 값이라 오류 문구에 넣지 않는다.
package block

import (
	"encoding/json"
	"net/url"
	"path"
	"strings"
	"time"
)

const (
	// MaxLineBytes는 줄바꿈을 뺀 접근 로그 한 줄의 상한이다.
	MaxLineBytes = 512 << 10
	// MaxPathBytes는 질의를 뗀 경로의 상한이다.
	MaxPathBytes = 8 << 10
)

// Drop은 접근 로그 한 줄을 버린 이유다. 빈 문자열은 버리지 않았다는 뜻이다.
type Drop string

const (
	DropTooLong        Drop = "too_long"
	DropMalformed      Drop = "malformed"
	DropBadTime        Drop = "bad_time"
	DropBadStatus      Drop = "bad_status"
	DropBadAddress     Drop = "bad_address"
	DropUntrustedProxy Drop = "untrusted_proxy"
	DropShortChain     Drop = "short_chain"
	DropChainMismatch  Drop = "chain_mismatch"
)

// Drops는 버리는 이유 전부를 설계 문서의 표 순서로 돌려준다.
func Drops() []Drop {
	return []Drop{
		DropTooLong, DropMalformed, DropBadTime, DropBadStatus,
		DropBadAddress, DropUntrustedProxy, DropShortChain, DropChainMismatch,
	}
}

// Line은 접근 로그 한 줄에서 꺼낸 필드다.
type Line struct {
	At                 time.Time // UTC
	Peer, ForwardedFor string    // 검증하지 않은 값
	Path               string    // 정리한 경로. 없으면 빈 문자열
	LongPath           bool
	Status             int
}

// ParseLine은 JSON 한 줄을 읽는다. bad_status일 때도 창 판정에 쓰도록 At을 채운다.
func ParseLine(data []byte) (Line, Drop) {
	// 포인터로 받는다. json.Unmarshal은 null에 오류를 내지 않는다.
	var raw *struct {
		Time   string `json:"time"`
		Peer   string `json:"peer"`
		XFF    string `json:"xff"`
		Path   string `json:"path"`
		Status *int   `json:"status"`
	}
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return Line{}, DropMalformed
	}
	at, err := time.Parse(time.RFC3339, raw.Time)
	if err != nil {
		return Line{}, DropBadTime
	}
	l := Line{At: at.UTC()}
	// 0은 게이트웨이가 응답을 시작하지 못한 요청이다.
	if s := raw.Status; s == nil || (*s != 0 && (*s < 100 || *s > 599)) {
		return l, DropBadStatus
	}
	l.Status = *raw.Status
	l.Peer, l.ForwardedFor = raw.Peer, raw.XFF
	l.Path, l.LongPath = cleanPath(raw.Path)
	return l, ""
}

// cleanPath는 같은 곳을 가리키는 표기를 하나로 모은다. 둘째 값은 상한을 넘었는지다.
func cleanPath(p string) (string, bool) {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	if len(p) > MaxPathBytes {
		return "", true
	}
	if decoded, err := url.PathUnescape(p); err == nil {
		p = decoded
	}
	return path.Clean(p), false
}
