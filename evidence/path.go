package evidence

import (
	"cmp"
	"slices"
	"time"
)

// PathItem은 임계 경로의 span 하나다.
type PathItem struct {
	SpanID string
	Self   time.Duration // 임계 경로에서 이 span이 직접 쓴 시간. 0일 수 있음
}

// CriticalPath는 루트의 시간을 경로의 span에 나눈 것이다.
type CriticalPath struct {
	Items   []PathItem // 경로가 지나간 순서(끝에서 앞으로)
	Dropped int        // 부모 시간 밖이거나 길이가 0이라 뺀 자식 수
}

// tree는 루트 아래의 span을 ID와 부모로 찾는다.
type tree struct {
	byID     map[string]Span
	children map[string][]Span
}

// newTree는 같은 ID가 둘이면 앞의 것만 쓴다. 루트는 누구의 자식도 아니어서,
// 부모가 하나씩인 span들로는 루트에서 닿는 순환이 생기지 않는다.
func newTree(spans []Span, rootID string) tree {
	t := tree{byID: map[string]Span{}, children: map[string][]Span{}}
	for _, s := range spans {
		if _, dup := t.byID[s.ID]; dup {
			continue
		}
		t.byID[s.ID] = s
		if s.ID != rootID && s.ParentID != "" {
			t.children[s.ParentID] = append(t.children[s.ParentID], s)
		}
	}
	return t
}

// Critical은 Jaeger UI의 방식으로 루트의 임계 경로를 구한다. Self의 합은 루트 길이와 같다.
// 루트가 없거나 길이가 0이면 ErrBadTrace다.
func Critical(spans []Span, rootID string) (CriticalPath, error) {
	t := newTree(spans, rootID)
	root, ok := t.byID[rootID]
	if !ok || root.End <= root.Start {
		return CriticalPath{}, ErrBadTrace
	}

	// 1단계: 자식의 시간을 부모 안으로 자른다. 남는 길이가 없으면 그 아래까지 뺀다.
	var path CriticalPath
	queue := []Span{root}
	clipped := map[string][]Span{}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, c := range t.children[p.ID] {
			c.Start, c.End = max(c.Start, p.Start), min(c.End, p.End)
			if c.End <= c.Start {
				path.Dropped++
				continue
			}
			clipped[p.ID] = append(clipped[p.ID], c)
			queue = append(queue, c)
		}
		// 늦게 끝난 것부터, 끝이 같으면 먼저 시작한 것, 그다음 ID 순.
		slices.SortFunc(clipped[p.ID], func(a, b Span) int {
			return cmp.Or(cmp.Compare(b.End, a.End), cmp.Compare(a.Start, b.Start), cmp.Compare(a.ID, b.ID))
		})
	}

	// 2~4단계: 끝에서 앞으로 간다. 시각은 줄기만 하므로 자식은 한 번씩만 본다.
	var walk func(s Span)
	walk = func(s Span) {
		at := len(path.Items)
		path.Items = append(path.Items, PathItem{SpanID: s.ID})
		var self int64
		cursor := s.End
		for _, c := range clipped[s.ID] {
			// 맞닿은 호출(c.End == cursor)도 이어진 것으로 본다.
			if c.End > cursor {
				continue
			}
			self += cursor - c.End
			walk(c)
			cursor = c.Start
		}
		path.Items[at].Self = time.Duration(self + cursor - s.Start)
	}
	walk(root)
	return path, nil
}

// SequentialCalls는 같은 대상을 한 번에 하나씩 차례로 부른 가장 긴 구간이다.
type SequentialCalls struct {
	Service, Name, Peer string
	Calls               int
	Total               time.Duration
	OnCriticalPath      bool
}

// target은 span을 합치는 단위다.
type target struct{ service, peer, name string }

func targetOf(s Span) target { return target{s.Service, s.Peer, s.Name} }

func compareTarget(a, b target) int {
	return cmp.Or(cmp.Compare(a.service, b.service), cmp.Compare(a.peer, b.peer), cmp.Compare(a.name, b.name))
}

// Sequential은 루트 아래의 CLIENT span을 대상별로 묶어, 같은 대상의 다른 호출과 겹치지 않은 호출이
// min개 이상 이어진 대상을 돌려준다. 다른 SERVER span 아래는 보지 않는다. 합이 큰 순서다.
func Sequential(spans []Span, rootID string, path CriticalPath, min int) []SequentialCalls {
	t := newTree(spans, rootID)
	calls := map[target][]Span{}
	queue := []string{rootID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, c := range t.children[id] {
			if c.Kind == KindServer {
				continue
			}
			if c.Kind == KindClient {
				calls[targetOf(c)] = append(calls[targetOf(c)], c)
			}
			queue = append(queue, c.ID)
		}
	}
	onPath := map[string]bool{}
	for _, item := range path.Items {
		onPath[item.SpanID] = true
	}

	var out []SequentialCalls
	for k, group := range calls {
		slices.SortFunc(group, func(a, b Span) int {
			return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End), cmp.Compare(a.ID, b.ID))
		})
		var best []Span
		first := 0
		var ended int64 // 앞 호출들이 모두 끝난 시각
		for i, s := range group {
			// 시작 순이라, 뒤 호출과 겹치는지는 바로 다음 것만 보면 된다.
			overlaps := (i > 0 && s.Start < ended) || (i+1 < len(group) && group[i+1].Start < s.End)
			ended = max(ended, s.End)
			if overlaps {
				first = i + 1
				continue
			}
			if i+1-first > len(best) {
				best = group[first : i+1]
			}
		}
		if len(best) < min {
			continue
		}
		c := SequentialCalls{Service: k.service, Name: k.name, Peer: k.peer, Calls: len(best)}
		for _, s := range best {
			c.Total += time.Duration(s.End - s.Start)
			c.OnCriticalPath = c.OnCriticalPath || onPath[s.ID]
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b SequentialCalls) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total),
			compareTarget(target{a.Service, a.Peer, a.Name}, target{b.Service, b.Peer, b.Name}))
	})
	return out
}
