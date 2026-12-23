package sketch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type cacheSpan struct {
	service, prefix string
	hit             any // nil이면 속성을 넣지 않음
	end             time.Time
	dur             time.Duration
	id              string // 비면 새로 매김
}

func item(hit bool, ms int) cacheSpan {
	return cacheSpan{service: "shop", prefix: "item:", hit: hit, end: hour.Add(time.Minute), dur: time.Duration(ms) * time.Millisecond}
}

func keyed(service, prefix string) cacheSpan {
	s := item(true, 1)
	s.service, s.prefix = service, prefix
	return s
}

// cacheDoc은 span마다 resourceSpans 하나를 둔 INTERNAL 캐시 span의 OTLP JSON 한 줄이다.
func cacheDoc(spans ...cacheSpan) string {
	var rs []any
	for _, s := range spans {
		lastSpanID++
		id := s.id
		if id == "" {
			id = fmt.Sprint(lastSpanID)
		}
		attrs := []any{map[string]any{"key": "opsboard.cache.key_prefix", "value": map[string]any{"stringValue": s.prefix}}}
		if s.hit != nil {
			attrs = append(attrs, map[string]any{"key": "opsboard.cache.hit", "value": map[string]any{"boolValue": s.hit}})
		}
		rs = append(rs, map[string]any{
			"resource": map[string]any{"attributes": []any{map[string]any{"key": "service.name", "value": map[string]any{"stringValue": s.service}}}},
			"scopeSpans": []any{map[string]any{"spans": []any{map[string]any{
				"traceId": "c", "spanId": id, "kind": 1,
				"startTimeUnixNano": fmt.Sprint(s.end.Add(-s.dur).UnixNano()),
				"endTimeUnixNano":   fmt.Sprint(s.end.UnixNano()),
				"attributes":        attrs,
			}}}},
		})
	}
	b, err := json.Marshal(map[string]any{"resourceSpans": rs})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func cacheRows(t *testing.T, s *Store) []CacheWindow {
	t.Helper()
	ws, _, err := s.CacheWindows(t.Context(), hour.Add(-24*time.Hour), hour.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func prefixes(ws []CacheWindow) string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Service+"/"+w.KeyPrefix)
	}
	return strings.Join(out, " ")
}

func TestIngestCacheAggregates(t *testing.T) {
	s := open(t, DefaultConfig())
	later := item(false, 7)
	later.end = hour.Add(time.Hour)
	ingestDoc(t, s, cacheDoc(item(true, 2), item(false, 120), later))
	r := ingestDoc(t, s, cacheDoc(item(true, 4), item(false, 100)))
	if r.NotServer != 2 || r.Accepted != 0 || r.Cache != (CacheReport{Spans: 2, Accepted: 2}) {
		t.Fatalf("report = %+v", r)
	}
	ws, stats, err := s.CacheWindows(t.Context(), hour, hour.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := []CacheWindow{
		{Start: hour, Service: "shop", KeyPrefix: "item:", Hits: 2, Misses: 2, HitNS: 6e6, MissNS: 220e6},
		{Start: hour.Add(time.Hour), Service: "shop", KeyPrefix: "item:", Misses: 1, MissNS: 7e6},
	}
	if !slices.Equal(ws, want) {
		t.Fatalf("windows = %+v", ws)
	}
	if len(stats) != 3 || stats[0] != (CacheStats{Start: hour, Received: 4, Accepted: 4}) ||
		stats[2] != (CacheStats{Start: hour.Add(2 * time.Hour)}) {
		t.Fatalf("stats = %+v", stats)
	}
	// 캐시 span만 있는 창은 서버 집계에 행을 만들지 않는다.
	var serverRows int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM window_stats").Scan(&serverRows); err != nil || serverRows != 0 {
		t.Fatal(serverRows, err)
	}
	if _, _, err := s.CacheWindows(t.Context(), hour, hour); !errors.Is(err, ErrBadRange) {
		t.Errorf("err = %v", err)
	}
}

func TestIngestCacheJudgement(t *testing.T) {
	cfg := DefaultConfig()
	at := func(edit func(*cacheSpan)) string {
		v := item(true, 1)
		edit(&v)
		return cacheDoc(v)
	}
	text := strings.Replace(at(func(*cacheSpan) {}), `"stringValue":"item:"`, `"intValue":"7"`, 1)
	reversed := at(func(v *cacheSpan) { v.dur = -time.Second })
	server := strings.Replace(at(func(*cacheSpan) {}), `"kind":1`, `"kind":2`, 1)
	for name, c := range map[string]struct {
		doc  string
		want CacheReport
	}{
		"reversed":       {reversed, CacheReport{Spans: 1, BadTime: 1}},
		"old":            {at(func(v *cacheSpan) { v.end = now.Add(-cfg.Retention - time.Nanosecond) }), CacheReport{Spans: 1, TooOld: 1}},
		"future":         {at(func(v *cacheSpan) { v.end = now.Add(cfg.FutureSkew + time.Nanosecond) }), CacheReport{Spans: 1, TooNew: 1}},
		"no_service":     {at(func(v *cacheSpan) { v.service = "" }), CacheReport{Spans: 1, NoService: 1}},
		"not_string":     {text, CacheReport{Spans: 1, BadPrefix: 1}},
		"starts_digit":   {at(func(v *cacheSpan) { v.prefix = "1item:" }), CacheReport{Spans: 1, BadPrefix: 1}},
		"space":          {at(func(v *cacheSpan) { v.prefix = "item :" }), CacheReport{Spans: 1, BadPrefix: 1}},
		"too_long_name":  {at(func(v *cacheSpan) { v.prefix = strings.Repeat("a", 65) }), CacheReport{Spans: 1, BadPrefix: 1}},
		"longest_name":   {at(func(v *cacheSpan) { v.prefix = strings.Repeat("a:", 32) }), CacheReport{Spans: 1, Accepted: 1}},
		"no_hit":         {at(func(v *cacheSpan) { v.hit = nil }), CacheReport{Spans: 1, NoHit: 1}},
		"hit_not_bool":   {at(func(v *cacheSpan) { v.hit = "true" }), CacheReport{Spans: 1, NoHit: 1}},
		"server_is_skip": {server, CacheReport{}},
		"duplicate":      {cacheDoc(cacheSpan{service: "shop", prefix: "item:", hit: true, end: hour, id: "d"}, cacheSpan{service: "shop", prefix: "item:", hit: true, end: hour, id: "d"}), CacheReport{Spans: 2, DuplicateSpans: 1, Accepted: 1}},
	} {
		if got := ingestDoc(t, open(t, cfg), c.doc).Cache; got != c.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestIngestCacheRejectsRawKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	s := openAt(t, path, DefaultConfig())
	r := ingestDoc(t, s, cacheDoc(keyed("shop", "item:98765432"), keyed("shop", "sess:9f86d081884c7d65")))
	if r.Cache.BadPrefix != 2 || r.Cache.Accepted != 0 || len(cacheRows(t, s)) != 0 {
		t.Fatalf("report = %+v, rows = %+v", r.Cache, cacheRows(t, s))
	}
	files, err := filepath.Glob(path + "*")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("98765432")) || bytes.Contains(b, []byte("9f86d081884c7d65")) {
			t.Errorf("%s에 실제 키가 남음", filepath.Base(f))
		}
	}
}

func TestIngestCachePrefixLimit(t *testing.T) {
	limit := func(window, service int) Config {
		cfg := DefaultConfig()
		cfg.MaxCachePrefixesPerWindow, cfg.MaxCachePrefixesPerService = window, service
		return cfg
	}
	for name, c := range map[string]struct {
		cfg  Config
		want string
	}{
		"window":  {limit(2, 2), "x/a x/b"},
		"service": {limit(10, 2), "x/a x/b y/a"},
	} {
		s := open(t, c.cfg)
		first := ingestDoc(t, s, cacheDoc(keyed("x", "a"), keyed("x", "b"), keyed("x", "c")))
		// 이미 있는 접두사는 상한에 닿아도 받고, 상한은 호출을 넘어 센다.
		second := ingestDoc(t, s, cacheDoc(keyed("x", "d"), keyed("x", "a"), keyed("y", "a")))
		ws := cacheRows(t, s)
		if first.Cache.KeyLimit != 1 || prefixes(ws) != c.want || ws[0].Hits != 2 ||
			second.Cache.KeyLimit+second.Cache.Accepted != 3 {
			t.Errorf("%s: %+v %+v %s", name, first.Cache, second.Cache, prefixes(ws))
		}
	}
	for _, cfg := range []Config{limit(0, 0), limit(1, 0), limit(1, 2)} {
		if _, err := Open(t.Context(), filepath.Join(t.TempDir(), "s.db"), cfg); !errors.Is(err, ErrBadConfig) {
			t.Errorf("%+v: err = %v", cfg, err)
		}
	}
}

func TestIngestCacheSameDocumentTwice(t *testing.T) {
	s := open(t, DefaultConfig())
	d := cacheDoc(item(false, 10))
	// 뒤 줄이 깨지면 앞 줄의 캐시 값도 문서 기록도 남지 않는다.
	if _, err := s.IngestOTLP(t.Context(), strings.NewReader(d+"\n{broken\n"), now); !errors.Is(err, ErrBadDocument) {
		t.Fatalf("err = %v", err)
	}
	if len(cacheRows(t, s)) != 0 {
		t.Fatal("롤백한 값이 남음")
	}
	ingestDoc(t, s, d)
	if r := ingestDoc(t, s, d); r.DuplicateDocuments != 1 || r.Cache != (CacheReport{}) {
		t.Fatalf("report = %+v", r)
	}
	if ws := cacheRows(t, s); len(ws) != 1 || ws[0].Misses != 1 {
		t.Fatalf("rows = %+v", ws)
	}
}

func TestIngestCacheRejectsLongSpan(t *testing.T) {
	s := open(t, DefaultConfig())
	long, edge := item(false, 0), item(false, 0)
	long.dur, edge.dur = time.Hour+time.Nanosecond, time.Hour
	r := ingestDoc(t, s, cacheDoc(long, edge))
	ws := cacheRows(t, s)
	if r.Cache != (CacheReport{Spans: 2, TooLong: 1, Accepted: 1}) || len(ws) != 1 || ws[0].MissNS != int64(time.Hour) {
		t.Fatalf("report = %+v, rows = %+v", r.Cache, ws)
	}
}

func TestPruneCache(t *testing.T) {
	cfg := DefaultConfig()
	s := open(t, cfg)
	ingestDoc(t, s, cacheDoc(item(true, 1)))
	count := func() (n int) {
		if err := s.db.QueryRowContext(t.Context(), "SELECT (SELECT count(*) FROM cache_window) + (SELECT count(*) FROM cache_stats)").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	edge := hour.Add(time.Hour).Add(cfg.Retention)
	if _, err := s.Prune(t.Context(), edge.Add(-time.Second)); err != nil || count() != 2 {
		t.Fatal(count(), err)
	}
	if _, err := s.Prune(t.Context(), edge); err != nil || count() != 0 {
		t.Fatal(count(), err)
	}
}

// 캐시 값을 쓰지 못하면 수집 전체가 실패하고 서버 span도 남지 않는다.
func TestIngestCacheSaveFailureStoresNothing(t *testing.T) {
	for _, table := range []string{"cache_window", "cache_stats"} {
		s := open(t, DefaultConfig())
		if _, err := s.db.ExecContext(t.Context(),
			"CREATE TRIGGER reject BEFORE INSERT ON "+table+" BEGIN SELECT RAISE(ABORT, 'no'); END"); err != nil {
			t.Fatal(err)
		}
		report, err := s.IngestOTLP(t.Context(), strings.NewReader(cacheDoc(item(true, 1))), hour.Add(time.Hour))
		if err == nil || report != (Report{}) {
			t.Fatalf("%s: %+v %v", table, report, err)
		}
		var documents int
		if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM ingested_document").Scan(&documents); err != nil {
			t.Fatal(err)
		}
		if documents != 0 {
			t.Errorf("%s: 문서 %d개가 남음", table, documents)
		}
	}
}
