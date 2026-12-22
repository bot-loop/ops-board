// Package accesslog는 게이트웨이 접근 로그를 합성한다. 게이트웨이가 peer를 XFF에 덧붙인 형식이다.
package accesslog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/netip"
	"slices"
	"strings"
	"time"
)

const (
	maxNormal   = 200
	maxRequests = 1_000_000 // 전부 메모리에 두고 정렬하므로 둔 상한
)

// proxies는 게이트웨이에서 가까운 순서의 자기 프록시 주소다.
var proxies = []string{"10.0.0.1", "10.0.0.2"}

// Attacker는 한 경로에 요청을 몰아 보내는 클라이언트다.
type Attacker struct {
	IP        netip.Addr
	Path      string
	Requests  int
	Status    int
	ForgedXFF string // 클라이언트가 보낸 XFF. 없으면 빈 문자열
}

// Options는 합성할 로그의 내용이다. 같은 값이면 바이트까지 같은 로그가 나온다.
type Options struct {
	Seed      uint64
	From      time.Time
	Window    time.Duration
	Hops      int // 0~2. 프록시 주소는 10.0.0.1, 10.0.0.2
	Normal    int // 보통 클라이언트 수, 0~200. 198.51.100.1부터
	Attackers []Attacker
}

type entry struct {
	at     time.Time
	client netip.Addr
	forged string
	path   string
	status int
}

type line struct {
	Time   string `json:"time"`
	Peer   string `json:"peer"`
	XFF    string `json:"xff"`
	Path   string `json:"path"`
	Status int    `json:"status"`
}

func (o Options) validate() error {
	switch {
	case o.Window <= 0:
		return errors.New("window는 0보다 커야 함")
	case o.Hops < 0 || o.Hops > len(proxies):
		return fmt.Errorf("hops는 0~%d", len(proxies))
	case o.Normal < 0 || o.Normal > maxNormal:
		return fmt.Errorf("normal은 0~%d", maxNormal)
	}
	for _, a := range o.Attackers {
		switch {
		case !a.IP.IsValid() || a.IP.Zone() != "":
			return errors.New("공격자 주소가 없거나 존이 있음")
		case !strings.HasPrefix(a.Path, "/"):
			return errors.New("공격 경로는 /로 시작해야 함")
		case a.Requests < 1 || a.Requests > maxRequests:
			return fmt.Errorf("공격 요청 수는 1~%d", maxRequests)
		case a.Status != 0 && (a.Status < 100 || a.Status > 599):
			return errors.New("응답 코드는 0이나 100~599")
		}
	}
	return nil
}

// entries는 시각 순서의 요청 목록이다. 공격 요청은 창에 고르게 나눈다.
func (o Options) entries() []entry {
	rng := rand.New(rand.NewPCG(o.Seed, 0))
	from := o.From.UTC()
	normalPaths := []string{"/", "/products", "/orders"}
	var out []entry
	ip := netip.MustParseAddr("198.51.100.1")
	for range o.Normal {
		for range 1 + rng.IntN(20) {
			at := from.Add(time.Duration(rng.Int64N(int64(o.Window))).Truncate(time.Millisecond))
			out = append(out, entry{at: at, client: ip, path: normalPaths[rng.IntN(len(normalPaths))], status: 200})
		}
		ip = ip.Next()
	}
	for _, a := range o.Attackers {
		step := o.Window / time.Duration(a.Requests)
		for i := range a.Requests {
			at := from.Add((time.Duration(i) * step).Truncate(time.Millisecond))
			out = append(out, entry{at: at, client: a.IP, forged: a.ForgedXFF, path: a.Path, status: a.Status})
		}
	}
	slices.SortStableFunc(out, func(a, b entry) int { return a.at.Compare(b.at) })
	return out
}

// line은 클라이언트가 프록시 hops개를 거쳐 게이트웨이에 닿은 요청의 로그다.
func (e entry) line(hops int) line {
	var xff []string
	if e.forged != "" {
		xff = append(xff, e.forged)
	}
	xff = append(xff, e.client.String())
	for i := hops - 1; i >= 0; i-- {
		xff = append(xff, proxies[i])
	}
	return line{
		Time: e.at.Format(time.RFC3339Nano), Peer: xff[len(xff)-1], XFF: strings.Join(xff, ","),
		Path: e.path, Status: e.status,
	}
}

// Write는 접근 로그를 JSON Lines로 쓴다. 범위 밖 값은 아무것도 쓰기 전에 오류다.
func Write(w io.Writer, o Options) error {
	if err := o.validate(); err != nil {
		return fmt.Errorf("accesslog: %w", err)
	}
	enc := json.NewEncoder(w)
	for _, e := range o.entries() {
		if err := enc.Encode(e.line(o.Hops)); err != nil {
			return fmt.Errorf("accesslog: 쓰기: %w", err)
		}
	}
	return nil
}
