package evidence

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

func (f *fake) CacheMissTraces(_ context.Context, _ CacheMissQuery) ([]Match, error) {
	return slices.Clone(f.matches[0]), f.fail["search"]
}

var firstHour = time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)

// window는 적중과 미스의 건수와 건당 ms로 만든 h번째 시간 창이다.
func window(prefix string, h int, hits, hitMS, misses, missMS int64) sketch.CacheWindow {
	return sketch.CacheWindow{Start: firstHour.Add(time.Duration(h) * time.Hour), Service: "shop", KeyPrefix: prefix,
		Hits: hits, Misses: misses, HitNS: hits * hitMS * 1e6, MissNS: misses * missMS * 1e6}
}

func TestRankCacheOrder(t *testing.T) {
	// a는 미스 수와 미스 시간 합이 크지만 적중과 차이가 작다.
	got := RankCache([]sketch.CacheWindow{window("a", 0, 1, 100, 10, 101), window("b", 0, 1, 1, 1, 500)})
	if len(got) != 2 || got[0].KeyPrefix != "b" || got[0].CostMS != 499 || got[1].CostMS != 10 {
		t.Fatalf("got = %+v", got)
	}
	// 비용이 같으면 서비스, 접두사 순이다.
	tie := []sketch.CacheWindow{window("b", 0, 1, 1, 1, 2), window("c", 0, 1, 1, 1, 2), window("a", 0, 1, 1, 1, 2)}
	tie[1].Service = "api"
	got = RankCache(tie)
	if got[0].KeyPrefix != "c" || got[1].KeyPrefix != "a" || got[2].KeyPrefix != "b" {
		t.Fatalf("tie = %+v", got)
	}
}

func TestRankCacheSumsPerHour(t *testing.T) {
	// 뒤 창을 먼저 넣어도 시간 순으로 낸다. 범위 평균(55ms)으로 한 번에 계산하면 250이 된다.
	got := RankCache([]sketch.CacheWindow{window("a", 1, 1, 100, 3, 120), window("a", 0, 1, 10, 1, 110)})
	want := []CacheHour{
		{Start: firstHour, Hits: 1, Misses: 1, CostMS: 100},
		{Start: firstHour.Add(time.Hour), Hits: 1, Misses: 3, CostMS: 60},
	}
	c := got[0]
	if len(got) != 1 || c.CostMS != 160 || c.Hits != 2 || c.Misses != 4 || c.HitBaseline != "hour" || !slices.Equal(c.Hours, want) {
		t.Fatalf("got = %+v", got)
	}
}

func TestRankCacheBaseline(t *testing.T) {
	for name, c := range map[string]struct {
		windows  []sketch.CacheWindow
		cost     float64
		baseline string
	}{
		"range":            {[]sketch.CacheWindow{window("a", 0, 2, 10, 0, 0), window("a", 1, 0, 0, 1, 110)}, 100, "range"},
		"none":             {[]sketch.CacheWindow{window("a", 0, 0, 0, 2, 110)}, 220, "none"},
		"weakest_is_first": {[]sketch.CacheWindow{window("a", 0, 0, 0, 1, 110), window("a", 1, 1, 10, 1, 20)}, 110, "range"},
	} {
		t.Run(name, func(t *testing.T) {
			got := RankCache(c.windows)[0]
			if got.CostMS != c.cost || got.HitBaseline != c.baseline {
				t.Fatalf("got = %+v", got)
			}
		})
	}
}

func TestRankCacheKeepsNegative(t *testing.T) {
	got := RankCache([]sketch.CacheWindow{window("a", 0, 1, 100, 2, 10)})
	if got[0].CostMS != -180 || got[0].Hours[0].CostMS != -180 {
		t.Fatalf("got = %+v", got)
	}
}

// missTrace는 루트 server(0~100) 아래의 span들이다. 미스 span의 ID는 miss다.
func missTrace(spans ...Span) Trace {
	return Trace{ID: "t", Spans: append([]Span{{ID: "root", Kind: KindServer, Start: 0, End: 100}}, spans...)}
}

func TestMissOnPath(t *testing.T) {
	miss := func(parent string, start, end int64) Span {
		return Span{ID: "miss", ParentID: parent, Start: start, End: end}
	}
	for name, c := range map[string]struct {
		trace Trace
		want  OnPath
	}{
		"on": {missTrace(miss("root", 10, 90)), OnPath{Checked: 1, OnPath: 1}},
		// 겹친 채 더 늦게 끝나는 형제가 있어 경로에 들지 않는다. 루트를 미스 span으로 잡으면 언제나 경로 위가 된다.
		"off":       {missTrace(Span{ID: "a", ParentID: "root", Start: 10, End: 90}, miss("root", 20, 60)), OnPath{Checked: 1}},
		"self_zero": {missTrace(miss("root", 10, 90), Span{ID: "db", ParentID: "miss", Start: 10, End: 90}), OnPath{Checked: 1, OnPath: 1}},
		"no_span":   {missTrace(), OnPath{}},
		"cycle":     {missTrace(Span{ID: "miss", ParentID: "b", Start: 10, End: 90}, Span{ID: "b", ParentID: "miss", Start: 0, End: 100}), OnPath{Checked: 1, OnPath: 1}},
		"zero_root": {Trace{Spans: []Span{miss("", 10, 10)}}, OnPath{}},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{matches: map[int64][]Match{0: {{TraceID: "t", SpanID: "miss"}}}, traces: map[string]Trace{"t": c.trace}}
			got, err := MissOnPath(t.Context(), f, CacheMissQuery{Limit: 3})
			if err != nil || got != c.want {
				t.Fatalf("got = %+v, err = %v", got, err)
			}
		})
	}
}

func TestMissOnPathFailures(t *testing.T) {
	matches := map[int64][]Match{0: {{TraceID: "gone", SpanID: "miss"}, {TraceID: "t", SpanID: "miss"}}}
	ok := missTrace(Span{ID: "miss", ParentID: "root", Start: 10, End: 90})
	f := &fake{matches: matches, traces: map[string]Trace{"t": ok}}
	if got, err := MissOnPath(t.Context(), f, CacheMissQuery{}); err != nil || got != (OnPath{Checked: 1, OnPath: 1}) {
		t.Fatalf("사라진 trace: %+v %v", got, err)
	}
	for _, key := range []string{"search", "t"} {
		f := &fake{matches: matches, traces: map[string]Trace{"t": ok}, fail: map[string]error{key: &BackendError{Reason: reasonTimeout}}}
		if got, err := MissOnPath(t.Context(), f, CacheMissQuery{}); !errors.Is(err, ErrBackend) || got != (OnPath{}) {
			t.Errorf("%s: %+v %v", key, got, err)
		}
	}
}
