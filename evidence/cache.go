package evidence

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

// 적중 평균을 어디서 구했는지다. 뒤로 갈수록 약한 근거다.
const (
	baselineHour  = "hour"  // 그 시간 창의 적중
	baselineRange = "range" // 조회 범위 전체의 적중
	baselineNone  = "none"  // 적중이 없어 0으로 둠
)

var baselineRank = map[string]int{baselineHour: 0, baselineRange: 1, baselineNone: 2}

// CacheCost는 (서비스, 접두사) 하나의 미스 비용이다. CostMS가 음수면 캐시가 원본보다 느린 것이다.
type CacheCost struct {
	Service, KeyPrefix string
	Hits, Misses       int64
	CostMS             float64
	HitBaseline        string // hour, range, none. 여러 창이면 가장 약한 것
	Hours              []CacheHour
}

// CacheHour는 시간 창 하나의 미스 비용이다.
type CacheHour struct {
	Start        time.Time
	Hits, Misses int64
	CostMS       float64
}

// RankCache는 창마다 (미스 시간 합 - 미스 수 × 적중 평균)을 구해 합이 큰 순서로 돌려준다.
// 같으면 서비스, 접두사의 바이트 순서다. 비용은 ms 소수 셋째 자리까지다.
func RankCache(ws []sketch.CacheWindow) []CacheCost {
	type key struct{ service, prefix string }
	groups := map[key][]sketch.CacheWindow{}
	for _, w := range ws {
		k := key{w.Service, w.KeyPrefix}
		groups[k] = append(groups[k], w)
	}
	var out []CacheCost
	for k, group := range groups {
		slices.SortFunc(group, func(a, b sketch.CacheWindow) int { return a.Start.Compare(b.Start) })
		c := CacheCost{Service: k.service, KeyPrefix: k.prefix, HitBaseline: baselineHour}
		var hitNS int64
		for _, w := range group {
			c.Hits += w.Hits
			c.Misses += w.Misses
			hitNS += w.HitNS
		}
		var total float64
		for _, w := range group {
			average, baseline := 0.0, baselineNone
			switch {
			case w.Hits > 0:
				average, baseline = float64(w.HitNS)/float64(w.Hits), baselineHour
			case c.Hits > 0:
				average, baseline = float64(hitNS)/float64(c.Hits), baselineRange
			}
			if baselineRank[baseline] > baselineRank[c.HitBaseline] {
				c.HitBaseline = baseline
			}
			cost := (float64(w.MissNS) - float64(w.Misses)*average) / 1e6
			total += cost
			c.Hours = append(c.Hours, CacheHour{Start: w.Start, Hits: w.Hits, Misses: w.Misses, CostMS: round3(cost)})
		}
		c.CostMS = round3(total)
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b CacheCost) int {
		return cmp.Or(cmp.Compare(b.CostMS, a.CostMS), cmp.Compare(a.Service, b.Service), cmp.Compare(a.KeyPrefix, b.KeyPrefix))
	})
	return out
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

// OnPath는 확인한 표본 수와 그중 미스 span이 임계 경로에 있던 수다.
type OnPath struct{ Checked, OnPath int }

// MissOnPath는 표본 미스 span이 요청 전체의 임계 경로에 있는지 센다.
// 루트는 미스 span에서 부모를 따라 올라간 맨 위 span이다. 사라진 trace와 쓸 수 없는 trace는 세지 않는다.
func MissOnPath(ctx context.Context, src Source, q CacheMissQuery) (OnPath, error) {
	matches, err := src.CacheMissTraces(ctx, q)
	if err != nil {
		return OnPath{}, err
	}
	var out OnPath
	for _, m := range matches {
		trace, err := src.Trace(ctx, m.TraceID)
		if errors.Is(err, ErrTraceNotFound) {
			continue
		}
		if err != nil {
			return OnPath{}, err
		}
		root, ok := top(trace.Spans, m.SpanID)
		if !ok {
			continue
		}
		path, err := Critical(trace.Spans, root)
		if errors.Is(err, ErrBadTrace) {
			continue
		}
		if err != nil {
			return OnPath{}, err
		}
		out.Checked++
		if slices.ContainsFunc(path.Items, func(i PathItem) bool { return i.SpanID == m.SpanID }) {
			out.OnPath++
		}
	}
	return out, nil
}

// top은 id에서 부모를 따라 올라간 맨 위 span의 ID다. id가 trace에 없으면 false다.
// 부모가 서로를 가리키면 이미 지난 span 앞에서 멈춘다.
func top(spans []Span, id string) (string, bool) {
	byID := newTree(spans, "").byID
	if _, ok := byID[id]; !ok {
		return "", false
	}
	seen := map[string]bool{id: true}
	for {
		parent := byID[id].ParentID
		if _, ok := byID[parent]; !ok || seen[parent] {
			return id, true
		}
		id, seen[parent] = parent, true
	}
}
