package block

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"
)

// 차단 제안의 상한이다. 값은 ontology block_ip 정의를 따른다.
const (
	MinBitsV4     = 24
	MinBitsV6     = 48
	MaxTTL        = 24 * time.Hour
	Approvals     = 2
	ApprovalValid = 30 * time.Minute
	MaxPerDay     = 50
)

// ErrBadTarget은 차단을 제안할 수 없는 대역이다.
var ErrBadTarget = errors.New("block: 차단할 수 없는 대역")

// protected는 차단하지 않는 대역이다. bot-approval ipblock의 목록에 IANA 등록부의 변환·터널 대역을 더했다.
// 문서용 대역은 테스트와 로컬 확인에 쓰므로 넣지 않는다.
var protected = prefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
	"::/96", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "100:0:0:1::/64", "2001::/23",
	"2002::/16", "5f00::/16", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
)

func prefixes(values ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(values))
	for i, v := range values {
		out[i] = netip.MustParsePrefix(v)
	}
	return out
}

// CheckTarget은 p가 정규형이고, 너무 넓지 않고, 보호 대역과 겹치지 않는지 본다.
// IPv4-mapped 대역은 보호 대역 ::ffff:0:0/96에 걸린다.
func CheckTarget(p netip.Prefix) error {
	reject := func(reason string) error { return fmt.Errorf("%w: %s: %s", ErrBadTarget, p, reason) }
	minBits := MinBitsV6
	if p.Addr().Is4() {
		minBits = MinBitsV4
	}
	switch {
	case !p.IsValid():
		return reject("대역이 아님")
	case p != p.Masked():
		return reject("호스트 비트가 남음")
	case p.Bits() < minBits:
		return reject(fmt.Sprintf("/%d보다 넓음", minBits))
	case Overlaps(protected, p):
		return reject("보호 대역")
	}
	return nil
}

// Overlaps는 p가 list의 대역 하나와라도 겹치는지다.
func Overlaps(list []netip.Prefix, p netip.Prefix) bool {
	return slices.ContainsFunc(list, p.Overlaps)
}
