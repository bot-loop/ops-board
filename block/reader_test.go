package block_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/block"
	"github.com/bot-loop/ops-board/local/accesslog"
)

var (
	from = time.Date(2026, 12, 28, 0, 55, 0, 0, time.UTC)
	to   = from.Add(5 * time.Minute)
)

func entry(at, peer, path string) string {
	return `{"time":"` + at + `","peer":"` + peer + `","xff":null,"path":"` + path + `","status":200}`
}

func good(path string) string { return entry("2026-12-28T00:56:00Z", "203.0.113.9", path) }

func read(t *testing.T, src io.Reader) (*block.Reader, []block.Request) {
	t.Helper()
	var got []block.Request
	r, err := block.NewReader(block.Chain{}, from, to, func(q block.Request) { got = append(got, q) })
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Read(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	return r, got
}

func paths(reqs []block.Request) []string {
	var out []string
	for _, q := range reqs {
		out = append(out, q.Path)
	}
	return out
}

func checkCounts(t *testing.T, r *block.Reader, records int64, dropped map[block.Drop]int64) {
	t.Helper()
	if r.Records != records || !maps.Equal(r.Dropped, dropped) {
		t.Errorf("records=%d dropped=%v; want %d %v", r.Records, r.Dropped, records, dropped)
	}
}

func TestReaderCountsBadLines(t *testing.T) {
	lines := []string{
		good("/first"),
		"",
		" \r",
		"not json",
		"null",
		`{"time":"yesterday","status":200}`,
		`{"time":"2026-12-28T00:56:00Z","status":700}`,
		entry("2026-12-28T00:56:00Z", "host", "/"),
		good("/" + strings.Repeat("a", block.MaxPathBytes)),
		good("/last") + "\r",
	}
	r, got := read(t, strings.NewReader(strings.Join(lines, "\n"))) // 마지막 줄에 줄바꿈이 없음
	checkCounts(t, r, 3, map[block.Drop]int64{
		block.DropMalformed: 2, block.DropBadTime: 1, block.DropBadStatus: 1, block.DropBadAddress: 1,
	})
	if want := []string{"/first", "", "/last"}; !slices.Equal(paths(got), want) {
		t.Errorf("paths = %q; want %q", paths(got), want)
	}
	if r.LongPaths != 1 {
		t.Errorf("LongPaths = %d; want 1", r.LongPaths)
	}
	want := block.Request{At: from.Add(time.Minute), Client: netip.MustParseAddr("203.0.113.9"), Path: "/first", Status: 200}
	if got[0] != want {
		t.Errorf("request = %+v; want %+v", got[0], want)
	}
}

// sized는 JSON 객체 뒤를 공백으로 채워 길이가 n인 줄을 만든다.
func sized(path string, n int) string {
	s := good(path)
	return s + strings.Repeat(" ", n-len(s))
}

func TestReaderSkipsLongLine(t *testing.T) {
	data := strings.Join([]string{
		sized("/max", block.MaxLineBytes),
		sized("/over", block.MaxLineBytes+1),
		sized("/huge", 3*block.MaxLineBytes),
		good("/after"),
		sized("/unterminated", block.MaxLineBytes+1),
	}, "\n")
	sources := map[string]func() io.Reader{
		"plain": func() io.Reader { return strings.NewReader(data) },
		// 호출자의 버퍼가 커도 상한은 같음
		"big_bufio": func() io.Reader { return bufio.NewReaderSize(strings.NewReader(data), 8*block.MaxLineBytes) },
	}
	for name, src := range sources {
		t.Run(name, func(t *testing.T) {
			r, got := read(t, src())
			checkCounts(t, r, 2, map[block.Drop]int64{block.DropTooLong: 3})
			if want := []string{"/max", "/after"}; !slices.Equal(paths(got), want) {
				t.Errorf("paths = %q; want %q", paths(got), want)
			}
		})
	}
}

func TestReaderWindow(t *testing.T) {
	tests := []struct {
		name, at string
		in       bool
	}{
		{"before", "2026-12-28T00:54:59.999Z", false},
		{"at_from", "2026-12-28T00:55:00Z", true},
		{"last", "2026-12-28T00:59:59.999Z", true},
		{"at_to", "2026-12-28T01:00:00Z", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 창 밖의 줄은 버린 수에도 넣지 않는다.
			data := entry(tt.at, "203.0.113.9", "/") + "\n" +
				entry(tt.at, "host", "/") + "\n" +
				`{"time":"` + tt.at + `","status":700}`
			r, _ := read(t, strings.NewReader(data))
			if tt.in {
				checkCounts(t, r, 1, map[block.Drop]int64{block.DropBadAddress: 1, block.DropBadStatus: 1})
			} else {
				checkCounts(t, r, 0, map[block.Drop]int64{})
			}
		})
	}
}

func TestReaderAcrossFiles(t *testing.T) {
	r, _ := read(t, strings.NewReader(good("/a")))
	if err := r.Read(context.Background(), strings.NewReader(good("/b")+"\nnull\n")); err != nil {
		t.Fatal(err)
	}
	checkCounts(t, r, 2, map[block.Drop]int64{block.DropMalformed: 1})
}

// errOnce는 err를 한 번만 내고 그 뒤로는 io.EOF다. 오류를 넘긴 Read는 EOF까지 가서 nil을 돌려준다.
type errOnce struct{ err error }

func (e *errOnce) Read([]byte) (int, error) {
	err := e.err
	e.err = io.EOF
	return 0, err
}

func TestReaderErrors(t *testing.T) {
	broken := errors.New("broken")
	for name, data := range map[string]string{
		"short":           good("/a") + "\n",
		"inside_overlong": sized("/over", 2*block.MaxLineBytes),
	} {
		t.Run(name, func(t *testing.T) {
			r, err := block.NewReader(block.Chain{}, from, to, func(block.Request) {})
			if err != nil {
				t.Fatal(err)
			}
			src := io.MultiReader(strings.NewReader(data), &errOnce{broken})
			if err := r.Read(context.Background(), src); !errors.Is(err, broken) {
				t.Errorf("Read = %v; want %v", err, broken)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	r, err := block.NewReader(block.Chain{}, from, to, func(block.Request) { n++; cancel() })
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Read(ctx, strings.NewReader(good("/a")+"\n"+good("/b"))); !errors.Is(err, context.Canceled) || n != 1 {
		t.Errorf("Read = %v, emitted %d; want context.Canceled, 1", err, n)
	}
}

func TestNewReader(t *testing.T) {
	emit := func(block.Request) {}
	if _, err := block.NewReader(block.Chain{TrustedHops: 1}, from, to, emit); !errors.Is(err, block.ErrBadChain) {
		t.Errorf("bad chain: %v", err)
	}
	if _, err := block.NewReader(block.Chain{}, to, from, emit); err == nil {
		t.Error("from after to: no error")
	}
}

func TestReaderFindsAttacker(t *testing.T) {
	attacker := netip.MustParseAddr("203.0.113.7")
	for hops := range 3 {
		t.Run("hops_"+strconv.Itoa(hops), func(t *testing.T) {
			var buf bytes.Buffer
			err := accesslog.Write(&buf, accesslog.Options{
				Seed: 1, From: from, Window: to.Sub(from), Hops: hops, Normal: 50,
				Attackers: []accesslog.Attacker{{IP: attacker, Path: "/login", Requests: 200, Status: 401, ForgedXFF: "192.0.2.1"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			chain := block.Chain{TrustedHops: hops, PeerInXFF: true}
			if hops > 0 {
				chain.Proxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
			}
			clients := map[netip.Addr]bool{}
			attacks := 0
			r, err := block.NewReader(chain, from, to, func(q block.Request) {
				clients[q.Client] = true
				if q.Client == attacker && q.Path == "/login" && q.Status == 401 {
					attacks++
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			total := int64(bytes.Count(buf.Bytes(), []byte("\n")))
			if err := r.Read(context.Background(), &buf); err != nil {
				t.Fatal(err)
			}
			checkCounts(t, r, total, map[block.Drop]int64{})
			if attacks != 200 || len(clients) != 51 || clients[netip.MustParseAddr("192.0.2.1")] {
				t.Errorf("attacks=%d clients=%d; want 200, 51", attacks, len(clients))
			}
		})
	}
}
