package evidence

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// sp는 "부모>ID 시작-끝" 꼴의 INTERNAL span이다.
func sp(parent, id string, start, end int64) Span {
	return Span{ID: id, ParentID: parent, Service: "api", Name: id, Start: start, End: end}
}

func pathString(p CriticalPath) string {
	var out []string
	for _, i := range p.Items {
		out = append(out, fmt.Sprintf("%s %d", i.SpanID, i.Self))
	}
	return strings.Join(out, ", ")
}

func TestCriticalPath(t *testing.T) {
	root := sp("", "r", 0, 100)
	cases := map[string]struct {
		spans   []Span
		want    string
		dropped int
	}{
		"serial":         {[]Span{sp("r", "A", 10, 40), sp("r", "B", 50, 90)}, "r 30, B 40, A 30", 0},
		"overlap":        {[]Span{sp("r", "A", 10, 60), sp("r", "B", 50, 90)}, "r 60, B 40", 0},
		"parallel":       {[]Span{sp("r", "A", 10, 90), sp("r", "B", 10, 60)}, "r 20, A 80", 0},
		"overflow":       {[]Span{sp("r", "A", 10, 150)}, "r 10, A 90", 0},
		"outside_parent": {[]Span{sp("r", "A", 110, 150), sp("r", "B", 40, 40), sp("A", "C", 120, 130)}, "r 100", 2},
		"nested": {[]Span{sp("r", "A", 10, 90), sp("A", "B", 20, 80), sp("B", "C", 30, 40)},
			"r 20, A 20, B 50, C 10", 0},
		"touching":  {[]Span{sp("r", "A", 0, 50), sp("r", "B", 50, 100)}, "r 0, B 50, A 50", 0},
		"same_end":  {[]Span{sp("r", "B", 20, 90), sp("r", "A", 10, 90)}, "r 20, A 80", 0},
		"same_span": {[]Span{sp("r", "B", 10, 90), sp("r", "A", 10, 90)}, "r 20, A 80", 0},
		// 뒤에 온 같은 ID(B의 자식 A)가 A→B→A를 만든다. 떨어진 순환도 둔다.
		"cycle": {[]Span{sp("r", "A", 10, 90), sp("A", "B", 20, 80), sp("B", "A", 20, 80),
			sp("x", "y", 0, 100), sp("y", "x", 0, 100)}, "r 20, A 20, B 60", 0},
		"duplicate_id": {[]Span{sp("r", "A", 10, 40), sp("r", "A", 50, 90)}, "r 70, A 30", 0},
		"unreachable":  {[]Span{sp("missing", "A", 10, 40), sp("", "B", 10, 40)}, "r 100", 0},
	}
	// 루트의 부모가 루트 아래를 가리켜도 루트는 자식이 되지 않는다.
	t.Run("root_parent_in_subtree", func(t *testing.T) {
		got, err := Critical([]Span{sp("A", "r", 0, 100), sp("r", "A", 10, 90)}, "r")
		if err != nil || pathString(got) != "r 20, A 80" {
			t.Fatalf("%q %v", pathString(got), err)
		}
	})
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := Critical(append([]Span{root}, c.spans...), "r")
			if err != nil || pathString(got) != c.want || got.Dropped != c.dropped {
				t.Fatalf("%q dropped %d %v, 기대 %q dropped %d", pathString(got), got.Dropped, err, c.want, c.dropped)
			}
		})
	}
}

func TestCriticalPathRejectsBadRoot(t *testing.T) {
	for name, spans := range map[string][]Span{
		"no_root":    {sp("", "a", 0, 10)},
		"empty_root": {sp("", "r", 10, 10)},
	} {
		if _, err := Critical(spans, "r"); err != ErrBadTrace {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestCriticalPathSumEqualsRoot(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for n := range 20000 {
		spans := []Span{sp("", "0", 100, 200)}
		for i := 1; i < 2+rng.IntN(12); i++ {
			start := rng.Int64N(220)
			spans = append(spans, sp(fmt.Sprint(rng.IntN(i)), fmt.Sprint(i), start, start+rng.Int64N(120)))
		}
		slices.Reverse(spans)
		path, err := Critical(spans, "0")
		if err != nil {
			t.Fatal(err)
		}
		var sum time.Duration
		for _, item := range path.Items {
			if item.Self < 0 {
				t.Fatalf("%d: 음수 직접 시간: %+v %+v", n, item, spans)
			}
			sum += item.Self
		}
		if sum != 100 {
			t.Fatalf("%d: 합 %d, 루트 100: %+v", n, sum, spans)
		}
	}
}

// call은 r 아래에서 inventory를 부른 CLIENT span이다.
func call(parent, id string, start, end int64) Span {
	return Span{ID: id, ParentID: parent, Service: "orders", Name: "GET /stock", Peer: "inventory", Kind: KindClient, Start: start, End: end}
}

func sequential(t *testing.T, min int, spans ...Span) []SequentialCalls {
	t.Helper()
	all := append([]Span{{ID: "r", Service: "orders", Kind: KindServer, Start: 0, End: 1000}}, spans...)
	path, err := Critical(all, "r")
	if err != nil {
		t.Fatal(err)
	}
	return Sequential(all, "r", path, min)
}

func TestSequential(t *testing.T) {
	five := []Span{call("r", "a", 0, 10), call("r", "b", 10, 20), call("r", "c", 30, 40), call("r", "d", 40, 50), call("r", "e", 60, 70)}
	cases := map[string]struct {
		min   int
		spans []Span
		calls int // 0이면 표시 없음
		total time.Duration
		path  bool
	}{
		"k":           {5, five, 5, 50, true},
		"k_minus_1":   {min: 5, spans: five[:4]},
		"overlapping": {min: 2, spans: []Span{call("r", "a", 0, 50), call("r", "b", 10, 60), call("r", "c", 20, 70)}},
		"pool_of_two": {min: 2, spans: []Span{call("r", "a", 0, 20), call("r", "b", 5, 25), call("r", "c", 20, 40), call("r", "d", 25, 45)}},
		// b~d는 서로 겹치지 않지만 a가 도는 동안의 호출이라 병렬이다.
		"under_long_call": {min: 2, spans: []Span{call("r", "a", 0, 50), call("r", "b", 10, 20), call("r", "c", 20, 30), call("r", "d", 30, 45)}},
		// a가 끝난 뒤 시작한 d~f만 순차다. d는 a의 끝에 맞닿는다.
		"serial_after_long_call": {3, []Span{call("r", "a", 0, 50), call("r", "b", 10, 20), call("r", "c", 20, 30),
			call("r", "d", 50, 60), call("r", "e", 60, 70), call("r", "f", 70, 80)}, 3, 30, true},
		// 겹쳐 나간 a, b는 세지 않고 그 뒤의 c~e만 센다.
		"serial_after_fanout": {3, []Span{call("r", "a", 0, 10), call("r", "b", 5, 15), call("r", "c", 20, 30),
			call("r", "d", 30, 40), call("r", "e", 40, 50)}, 3, 30, true},
		// 뒤에서 겹치는 d, e는 세지 않는다.
		"serial_before_fanout": {3, []Span{call("r", "a", 0, 10), call("r", "b", 10, 20), call("r", "c", 20, 30),
			call("r", "d", 30, 50), call("r", "e", 35, 45)}, 3, 30, true},
		// 사이에 낀 병렬 호출은 구간을 끊는다.
		"fanout_splits_run": {3, []Span{call("r", "a", 0, 10), call("r", "b", 10, 20), call("r", "c", 20, 40),
			call("r", "d", 25, 35), call("r", "e", 40, 50), call("r", "f", 50, 60)}, 0, 0, false},
		"internal_between": {2, []Span{sp("r", "i", 0, 100), call("i", "a", 0, 10), call("r", "b", 100, 130)}, 2, 40, true},
		"stops_at_server_span": {min: 2, spans: []Span{{ID: "s", ParentID: "r", Kind: KindServer, Start: 0, End: 100},
			call("s", "a", 0, 10), call("s", "b", 20, 30)}},
		"not_client": {min: 2, spans: []Span{sp("r", "a", 0, 10), sp("r", "a2", 20, 30)}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := sequential(t, c.min, c.spans...)
			if c.calls == 0 {
				if len(got) != 0 {
					t.Fatalf("got = %+v", got)
				}
				return
			}
			want := SequentialCalls{Service: "orders", Name: "GET /stock", Peer: "inventory", Calls: c.calls, Total: c.total, OnCriticalPath: c.path}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("got = %+v, 기대 %+v", got, want)
			}
		})
	}
}

func TestSequentialGroupsByTarget(t *testing.T) {
	other := func(c Span, peer string) Span { c.Peer = peer; return c }
	got := sequential(t, 2,
		call("r", "a", 0, 10), other(call("r", "b", 10, 100), "billing"), call("r", "c", 100, 110),
		other(call("r", "d", 110, 200), "billing"))
	if len(got) != 2 || got[0].Peer != "billing" || got[0].Total != 180 || got[1].Peer != "inventory" || got[1].Total != 20 {
		t.Fatalf("got = %+v", got)
	}
}

func TestSequentialOffCriticalPath(t *testing.T) {
	// 더 늦게 끝나는 형제가 두 호출을 덮는다.
	got := sequential(t, 2, sp("r", "long", 0, 900), call("r", "a", 10, 20), call("r", "b", 30, 40))
	if len(got) != 1 || got[0].OnCriticalPath {
		t.Fatalf("got = %+v", got)
	}
	got = sequential(t, 2, call("r", "a", 10, 20), call("r", "b", 30, 40))
	if len(got) != 1 || !got[0].OnCriticalPath {
		t.Fatalf("got = %+v", got)
	}
}
