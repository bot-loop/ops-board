package block

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// MaxTrustedHops는 게이트웨이 앞에 둘 수 있는 자기 프록시 수의 상한이다.
const MaxTrustedHops = 5

// 이보다 넓은 대역은 설정 실수로 본다.
const (
	minBitsV4 = 8
	minBitsV6 = 7
)

// ErrBadChain은 프록시 설정이 조건에 맞지 않을 때의 오류다.
var ErrBadChain = errors.New("block: 잘못된 프록시 설정")

// Chain은 게이트웨이 앞의 자기 프록시 구성이다.
type Chain struct {
	TrustedHops int
	PeerInXFF   bool // 게이트웨이가 로그를 쓰기 전에 peer를 XFF에 덧붙이는지
	Proxies     []netip.Prefix
}

// Validate는 홉 수와 프록시 대역이 맞는지 본다.
func (c Chain) Validate() error {
	if c.TrustedHops < 0 || c.TrustedHops > MaxTrustedHops {
		return fmt.Errorf("%w: trusted_hops는 0~%d", ErrBadChain, MaxTrustedHops)
	}
	if c.TrustedHops == 0 && len(c.Proxies) > 0 {
		return fmt.Errorf("%w: trusted_hops가 0이면 trusted_proxies를 두지 않음", ErrBadChain)
	}
	if c.TrustedHops > 0 && len(c.Proxies) == 0 {
		return fmt.Errorf("%w: trusted_hops가 1 이상이면 trusted_proxies가 필요함", ErrBadChain)
	}
	for _, p := range c.Proxies {
		if err := checkPrefix(p); err != nil {
			return fmt.Errorf("%w: 대역 %s: %w", ErrBadChain, p, err)
		}
	}
	return nil
}

// Client는 클라이언트 주소를 홉 수가 가리키는 자리에서만 고른다. Validate를 통과한 Chain을 전제한다.
// XFF는 오른쪽에서 필요한 개수만 읽는다. 왼쪽 값은 클라이언트가 마음대로 적을 수 있다.
func (c Chain) Client(peer, forwardedFor string) (netip.Addr, Drop) {
	p, ok := parseAddr(peer)
	if !ok {
		return netip.Addr{}, DropBadAddress
	}
	if c.TrustedHops == 0 {
		return p, ""
	}
	if !c.trusted(p) {
		return netip.Addr{}, DropUntrustedProxy
	}
	xff := rightToLeft{rest: forwardedFor, more: forwardedFor != ""}
	if c.PeerInXFF {
		last, drop := xff.next()
		if drop != "" {
			return netip.Addr{}, drop
		}
		if last != p {
			return netip.Addr{}, DropChainMismatch
		}
	}
	for hop := 1; ; hop++ {
		addr, drop := xff.next()
		if drop != "" || hop == c.TrustedHops {
			return addr, drop
		}
		if !c.trusted(addr) {
			return netip.Addr{}, DropUntrustedProxy
		}
	}
}

func (c Chain) trusted(a netip.Addr) bool {
	return slices.ContainsFunc(c.Proxies, func(p netip.Prefix) bool { return p.Contains(a) })
}

// rightToLeft는 XFF의 항목을 오른쪽부터 하나씩 꺼낸다.
type rightToLeft struct {
	rest string
	more bool
}

func (l *rightToLeft) next() (netip.Addr, Drop) {
	if !l.more {
		return netip.Addr{}, DropShortChain
	}
	i := strings.LastIndexByte(l.rest, ',')
	item := l.rest[i+1:]
	if i < 0 {
		l.more = false
	} else {
		l.rest = l.rest[:i]
	}
	addr, ok := parseAddr(strings.Trim(item, " \t"))
	if !ok {
		return netip.Addr{}, DropBadAddress
	}
	return addr, ""
}

// parseAddr은 존이 없는 주소만 받고 IPv4-mapped를 IPv4로 바꾼다.
// Prefix.Contains는 IPv4-mapped 주소를 IPv4 대역에 맞추지 않는다.
func parseAddr(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// ParsePrefix는 설정의 대역을 읽는다. 호스트 비트가 남은 값, IPv4-mapped, IPv4 /8보다 넓은 값, IPv6 /7보다 넓은 값은 오류다.
func ParsePrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err == nil {
		err = checkPrefix(p)
	}
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("block: 대역 %q: %w", s, err)
	}
	return p, nil
}

func checkPrefix(p netip.Prefix) error {
	minBits := minBitsV6
	if p.Addr().Is4() {
		minBits = minBitsV4
	}
	switch {
	case !p.IsValid():
		return errors.New("대역이 아님")
	case p != p.Masked():
		return errors.New("호스트 비트가 남음")
	case p.Addr().Is4In6():
		return errors.New("IPv4-mapped 대역")
	case p.Bits() < minBits:
		return fmt.Errorf("/%d보다 넓음", minBits)
	}
	return nil
}
