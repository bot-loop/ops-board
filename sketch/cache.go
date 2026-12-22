package sketch

// 캐시 span의 판정, 누적, 조회다. 계약은 docs/design/v0.1.md의 #6 절에 있다.

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/internal/otlp"
)

const (
	cachePrefixAttr = "opsboard.cache.key_prefix"
	cacheHitAttr    = "opsboard.cache.hit"
	// maxCacheSpan보다 긴 캐시 span은 버린다. 합이 int64를 넘지 않게 한다.
	maxCacheSpan = time.Hour
)

var cachePrefix = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:/-]{0,63}$`)

// CacheReport는 IngestOTLP 한 번의 캐시 span 판정이다. Spans는 DuplicateSpans부터 Accepted까지의 합과 같다.
type CacheReport struct {
	Spans                                 int64 // 접두사 속성이 있는 SERVER 아닌 span
	DuplicateSpans                        int64
	BadTime, TooOld, TooNew, TooLong      int64
	NoService, BadPrefix, NoHit, KeyLimit int64
	Accepted                              int64
}

// CacheWindow는 시간 창 하나의 (서비스, 접두사)별 적중과 미스 합이다.
type CacheWindow struct {
	Start              time.Time
	Service, KeyPrefix string
	Hits, Misses       int64
	HitNS, MissNS      int64
}

// CacheStats는 시간 창 하나에 들어온 캐시 span의 판정 결과다.
type CacheStats struct {
	Start                                                     time.Time
	Received, Accepted, NoService, BadPrefix, NoHit, KeyLimit int64
}

type cacheKey struct{ service, prefix string }

type cacheDelta struct{ hits, misses, hitNS, missNS int64 }

// cacheWindow는 이번 호출이 건드리는 시간 창 하나의 캐시 상태다.
type cacheWindow struct {
	stats      CacheStats
	keys       map[cacheKey]bool // DB에 있는 키와 이번 호출이 넣을 키
	perService map[string]int
	pending    map[cacheKey]*cacheDelta
}

func (w *cacheWindow) add(k cacheKey) {
	w.keys[k] = true
	w.perService[k.service]++
}

func isCache(s otlp.Span) bool {
	return !isServer(s) && slices.ContainsFunc(s.Attributes, func(a otlp.Attribute) bool { return a.Key == cachePrefixAttr })
}

// cacheSpan은 설계 문서의 순서대로 판정한다. 앞에서 걸리면 뒤를 보지 않는다.
func (in *ingest) cacheSpan(ctx context.Context, service string, hasService bool, sp otlp.Span) error {
	r := &in.report.Cache
	r.Spans++
	if sp.TraceID != "" && sp.SpanID != "" {
		id := spanID{sp.TraceID, sp.SpanID}
		if in.cacheSeen[id] {
			r.DuplicateSpans++
			return nil
		}
		in.cacheSeen[id] = true
	}
	start, end, ok := sp.Times()
	if !ok {
		r.BadTime++
		return nil
	}
	ended := time.Unix(0, end)
	switch {
	case ended.Before(in.now.Add(-in.s.cfg.Retention)):
		r.TooOld++
		return nil
	case ended.After(in.now.Add(in.s.cfg.FutureSkew)):
		r.TooNew++
		return nil
	case time.Duration(end-start) > maxCacheSpan:
		r.TooLong++
		return nil
	}

	w, err := in.cacheWindow(ctx, ended.UTC().Truncate(time.Hour))
	if err != nil {
		return err
	}
	w.stats.Received++
	if !hasService {
		w.stats.NoService++
		return nil
	}
	// 문자열이 아닌 값은 빈 문자열로 읽혀 형식 검사에 걸린다. ID 모양은 실제 키가 그대로 들어온 것이다.
	prefix, _ := otlp.String(sp.Attributes, cachePrefixAttr)
	if !cachePrefix.MatchString(prefix) || looksLikeID(prefix) {
		w.stats.BadPrefix++
		return nil
	}
	hit, ok := otlp.Bool(sp.Attributes, cacheHitAttr)
	if !ok {
		w.stats.NoHit++
		return nil
	}
	key := cacheKey{service, prefix}
	if !w.keys[key] {
		if len(w.keys) >= in.s.cfg.MaxCachePrefixesPerWindow || w.perService[service] >= in.s.cfg.MaxCachePrefixesPerService {
			w.stats.KeyLimit++
			return nil
		}
		w.add(key)
	}
	d := w.pending[key]
	if d == nil {
		d = &cacheDelta{}
		w.pending[key] = d
	}
	if hit {
		d.hits++
		d.hitNS += end - start
	} else {
		d.misses++
		d.missNS += end - start
	}
	w.stats.Accepted++
	return nil
}

func (in *ingest) cacheWindow(ctx context.Context, start time.Time) (*cacheWindow, error) {
	if w := in.cacheWindows[start.Unix()]; w != nil {
		return w, nil
	}
	w := &cacheWindow{stats: CacheStats{Start: start}, keys: map[cacheKey]bool{}, perService: map[string]int{}, pending: map[cacheKey]*cacheDelta{}}
	rows, err := in.tx.QueryContext(ctx, "SELECT service, key_prefix FROM cache_window WHERE window_start = ?", start.Unix())
	if err != nil {
		return nil, fmt.Errorf("기존 캐시 키 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k cacheKey
		if err := rows.Scan(&k.service, &k.prefix); err != nil {
			return nil, fmt.Errorf("기존 캐시 키 읽기: %w", err)
		}
		w.add(k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("기존 캐시 키 읽기: %w", err)
	}
	in.cacheWindows[start.Unix()] = w
	return w, nil
}

// saveCache는 모은 캐시 값을 기존 행에 더하고 창 통계를 Report에 더한다.
func (in *ingest) saveCache(ctx context.Context) error {
	r := &in.report.Cache
	for start, w := range in.cacheWindows {
		for k, d := range w.pending {
			if _, err := in.tx.ExecContext(ctx, `INSERT INTO cache_window
				(window_start, service, key_prefix, hits, misses, hit_ns, miss_ns) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (window_start, service, key_prefix) DO UPDATE SET
				hits = hits + excluded.hits, misses = misses + excluded.misses,
				hit_ns = hit_ns + excluded.hit_ns, miss_ns = miss_ns + excluded.miss_ns`,
				start, k.service, k.prefix, d.hits, d.misses, d.hitNS, d.missNS); err != nil {
				return fmt.Errorf("sketch: 캐시 창 저장: %w", err)
			}
		}
		st := w.stats
		if _, err := in.tx.ExecContext(ctx, `INSERT INTO cache_stats
			(window_start, received, accepted, no_service, bad_prefix, no_hit, key_limit) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (window_start) DO UPDATE SET
			received = received + excluded.received, accepted = accepted + excluded.accepted,
			no_service = no_service + excluded.no_service, bad_prefix = bad_prefix + excluded.bad_prefix,
			no_hit = no_hit + excluded.no_hit, key_limit = key_limit + excluded.key_limit`,
			start, st.Received, st.Accepted, st.NoService, st.BadPrefix, st.NoHit, st.KeyLimit); err != nil {
			return fmt.Errorf("sketch: 캐시 창 통계 저장: %w", err)
		}
		r.NoService += st.NoService
		r.BadPrefix += st.BadPrefix
		r.NoHit += st.NoHit
		r.KeyLimit += st.KeyLimit
		r.Accepted += st.Accepted
	}
	return nil
}

// CacheWindows는 범위의 캐시 집계와 모든 시간의 판정 결과를 같은 읽기 트랜잭션에서 읽는다.
// 집계는 시작, 서비스, 접두사의 바이트 순서다. 자료가 없는 시간의 판정 결과는 0으로 채운다.
func (s *Store) CacheWindows(ctx context.Context, from, to time.Time) ([]CacheWindow, []CacheStats, error) {
	if err := checkRange(from, to); err != nil {
		return nil, nil, err
	}
	tx, err := s.readTx(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var stats []CacheStats
	for t := from.UTC(); t.Before(to); t = t.Add(time.Hour) {
		stats = append(stats, CacheStats{Start: t})
	}
	statRows, err := tx.QueryContext(ctx, `SELECT window_start, received, accepted, no_service, bad_prefix, no_hit, key_limit
		FROM cache_stats WHERE window_start >= ? AND window_start < ?`, from.Unix(), to.Unix())
	if err != nil {
		return nil, nil, fmt.Errorf("sketch: 캐시 창 통계 읽기: %w", err)
	}
	defer func() { _ = statRows.Close() }()
	for statRows.Next() {
		var start int64
		var st CacheStats
		if err := statRows.Scan(&start, &st.Received, &st.Accepted, &st.NoService, &st.BadPrefix, &st.NoHit, &st.KeyLimit); err != nil {
			return nil, nil, fmt.Errorf("sketch: 캐시 창 통계 읽기: %w", err)
		}
		st.Start = time.Unix(start, 0).UTC()
		stats[(start-from.Unix())/3600] = st
	}
	if err := statRows.Err(); err != nil {
		return nil, nil, fmt.Errorf("sketch: 캐시 창 통계 읽기: %w", err)
	}

	rows, err := tx.QueryContext(ctx, `SELECT window_start, service, key_prefix, hits, misses, hit_ns, miss_ns
		FROM cache_window WHERE window_start >= ? AND window_start < ? ORDER BY window_start, service, key_prefix`, from.Unix(), to.Unix())
	if err != nil {
		return nil, nil, fmt.Errorf("sketch: 캐시 창 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var windows []CacheWindow
	for rows.Next() {
		var start int64
		var w CacheWindow
		if err := rows.Scan(&start, &w.Service, &w.KeyPrefix, &w.Hits, &w.Misses, &w.HitNS, &w.MissNS); err != nil {
			return nil, nil, fmt.Errorf("sketch: 캐시 창 읽기: %w", err)
		}
		w.Start = time.Unix(start, 0).UTC()
		windows = append(windows, w)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("sketch: 캐시 창 읽기: %w", err)
	}
	return windows, stats, nil
}
