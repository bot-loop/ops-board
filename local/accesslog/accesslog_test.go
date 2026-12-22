package accesslog

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var from = time.Date(2026, 12, 28, 0, 55, 0, 0, time.UTC)

func options() Options {
	return Options{
		Seed: 1, From: from, Window: 5 * time.Minute, Hops: 2, Normal: 3,
		Attackers: []Attacker{{IP: netip.MustParseAddr("203.0.113.7"), Path: "/login", Requests: 10, Status: 401, ForgedXFF: "192.0.2.1"}},
	}
}

func write(t *testing.T, o Options) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Write(&buf, o); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestWriteDeterministic(t *testing.T) {
	first := write(t, options())
	if again := write(t, options()); again != first {
		t.Error("같은 Options의 결과가 다름")
	}
	other := options()
	other.Seed = 2
	if write(t, other) == first {
		t.Error("Seed가 달라도 결과가 같음")
	}
}

func TestWriteLines(t *testing.T) {
	var last time.Time
	var attacks []time.Time
	normal := map[string]int{}
	for text := range strings.Lines(write(t, options())) {
		var l line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, l.Time)
		if err != nil {
			t.Fatal(err)
		}
		if at.Before(last) || at.Before(from) || !at.Before(from.Add(5*time.Minute)) {
			t.Errorf("시각 순서나 창이 어긋남: %s", l.Time)
		}
		last = at
		if l.Path == "/login" {
			attacks = append(attacks, at)
			if l.Peer != "10.0.0.1" || l.XFF != "192.0.2.1,203.0.113.7,10.0.0.2,10.0.0.1" || l.Status != 401 {
				t.Errorf("공격 줄 = %+v", l)
			}
			continue
		}
		client, _, _ := strings.Cut(l.XFF, ",")
		normal[client]++
	}
	if len(attacks) != 10 {
		t.Fatalf("공격 줄 = %d; want 10", len(attacks))
	}
	for i, at := range attacks {
		if want := from.Add(time.Duration(i) * 30 * time.Second); !at.Equal(want) {
			t.Errorf("공격 %d = %v; want %v", i, at, want)
		}
	}
	for _, client := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		if n := normal[client]; n < 1 || n > 20 {
			t.Errorf("%s 요청 = %d; want 1~20", client, n)
		}
	}
	if len(normal) != 3 {
		t.Errorf("보통 클라이언트 = %v", normal)
	}
}

func TestWriteRejects(t *testing.T) {
	tests := map[string]func(*Options){
		"window":          func(o *Options) { o.Window = 0 },
		"negative_hops":   func(o *Options) { o.Hops = -1 },
		"hops":            func(o *Options) { o.Hops = 3 },
		"negative_normal": func(o *Options) { o.Normal = -1 },
		"normal":          func(o *Options) { o.Normal = maxNormal + 1 },
		"no_ip":           func(o *Options) { o.Attackers[0].IP = netip.Addr{} },
		"zone":            func(o *Options) { o.Attackers[0].IP = netip.MustParseAddr("fe80::1%eth0") },
		"path":            func(o *Options) { o.Attackers[0].Path = "login" },
		"no_requests":     func(o *Options) { o.Attackers[0].Requests = 0 },
		"many_requests":   func(o *Options) { o.Attackers[0].Requests = maxRequests + 1 },
		"status":          func(o *Options) { o.Attackers[0].Status = 600 },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			o := options()
			change(&o)
			var buf bytes.Buffer
			if err := Write(&buf, o); err == nil || buf.Len() != 0 {
				t.Errorf("Write = %v, %d바이트; want 오류, 0바이트", err, buf.Len())
			}
		})
	}
}

type failingWriter struct{}

var errWrite = errors.New("write failed")

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestWriteError(t *testing.T) {
	if err := Write(failingWriter{}, options()); !errors.Is(err, errWrite) {
		t.Errorf("Write = %v; want %v", err, errWrite)
	}
}
