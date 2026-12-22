package block

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"
)

// Count는 검사 경로 하나의 요청 수다. Errors는 그 가운데 4xx다.
type Count struct{ Requests, Errors int64 }

// Client는 한 대역으로 묶은 클라이언트의 수다.
type Client struct {
	Prefix netip.Prefix
	Counts []Count // NewWindow의 paths와 같은 순서
}

// Window는 창 하나의 요청을 대역과 검사 경로별로 센다.
type Window struct {
	Overflow int64 // 상한 때문에 세지 못한 요청

	paths              []string
	ipv4Bits, ipv6Bits int
	maxClients         int
	clients            map[netip.Prefix][]Count
}

// NewWindow의 ipv4Bits와 ipv6Bits는 클라이언트를 묶는 폭이다.
func NewWindow(paths []string, ipv4Bits, ipv6Bits, maxClients int) *Window {
	return &Window{paths: paths, ipv4Bits: ipv4Bits, ipv6Bits: ipv6Bits, maxClients: maxClients,
		clients: map[netip.Prefix][]Count{}}
}

// Add는 요청 하나를 센다. 오류는 4xx뿐이다. 5xx를 세면 우리 쪽 장애 때 정상 사용자가 모두 대상이 된다.
func (w *Window) Add(r Request) {
	bits := w.ipv6Bits
	if r.Client.Is4() {
		bits = w.ipv4Bits
	}
	// Reader가 준 주소는 유효하고 폭은 규칙 파일 검사를 지난 값이라 실패하지 않는다.
	p, err := r.Client.Prefix(bits)
	if err != nil {
		panic(err)
	}
	counts, ok := w.clients[p]
	if !ok {
		if len(w.clients) >= w.maxClients {
			w.Overflow++
			return
		}
		counts = make([]Count, len(w.paths))
		w.clients[p] = counts
	}
	for i, path := range w.paths {
		// "/"는 경로를 모르는 요청까지 전부다.
		if path != "/" && r.Path != path && !strings.HasPrefix(r.Path, path+"/") {
			continue
		}
		counts[i].Requests++
		if r.Status >= 400 && r.Status <= 499 {
			counts[i].Errors++
		}
	}
}

// Clients는 센 대역을 Prefix 순서로 돌려준다.
func (w *Window) Clients() []Client {
	out := make([]Client, 0, len(w.clients))
	for p, counts := range w.clients {
		out = append(out, Client{Prefix: p, Counts: counts})
	}
	slices.SortFunc(out, func(a, b Client) int { return ComparePrefix(a.Prefix, b.Prefix) })
	return out
}

// ComparePrefix는 주소, 폭 순서다.
func ComparePrefix(a, b netip.Prefix) int {
	return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
}
