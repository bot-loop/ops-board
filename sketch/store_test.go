package sketch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"

	"github.com/bot-loop/ops-board/internal/sqlitedb"
)

var (
	now  = time.Date(2026, 12, 21, 4, 10, 0, 0, time.UTC)
	hour = time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
)

type span struct {
	service, method, route string
	end                    time.Time
	dur                    time.Duration
}

var lastSpanID int

// doc는 span마다 resourceSpans 하나를 둔 OTLP JSON 한 줄이다. spanId는 매번 새로 매긴다.
func doc(spans ...span) string {
	attr := func(k, v string) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
	}
	var rs []any
	for _, s := range spans {
		lastSpanID++
		rs = append(rs, map[string]any{
			"resource": map[string]any{"attributes": []any{attr("service.name", s.service)}},
			"scopeSpans": []any{map[string]any{"spans": []any{map[string]any{
				"traceId": "t", "spanId": fmt.Sprint(lastSpanID), "kind": 2,
				"startTimeUnixNano": fmt.Sprint(s.end.Add(-s.dur).UnixNano()),
				"endTimeUnixNano":   fmt.Sprint(s.end.UnixNano()),
				"attributes":        []any{attr("http.request.method", s.method), attr("http.route", s.route)},
			}}}},
		})
	}
	b, err := json.Marshal(map[string]any{"resourceSpans": rs})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// get은 hour 창에 끝난 GET 요청이다.
func get(service, route string) span {
	return span{service: service, method: "GET", route: route, end: hour.Add(time.Minute), dur: time.Millisecond}
}

func open(t *testing.T, cfg Config) *Store {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "s.db"), cfg)
}

func openAt(t *testing.T, path string, cfg Config) *Store {
	t.Helper()
	s, err := Open(context.Background(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func ingestAt(t *testing.T, s *Store, d string, at time.Time) Report {
	t.Helper()
	r, err := s.IngestOTLP(t.Context(), strings.NewReader(d), at)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func ingestDoc(t *testing.T, s *Store, d string) Report {
	t.Helper()
	return ingestAt(t, s, d, now)
}

func merged(t *testing.T, s *Store) []Aggregate {
	t.Helper()
	got, err := s.Merged(t.Context(), hour.Add(-24*time.Hour), hour.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func routes(a []Aggregate) string {
	var out []string
	for _, v := range a {
		out = append(out, v.Service+v.Route)
	}
	return strings.Join(out, " ")
}

func within(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01*want+1e-9 {
		t.Errorf("추정 %v, 실제 %v: 상대 오차 1%% 밖", got, want)
	}
}

func limits(window, service int) Config {
	cfg := DefaultConfig()
	cfg.MaxKeysPerWindow, cfg.MaxKeysPerService = window, service
	return cfg
}

func TestIngestKeyLimitPerWindow(t *testing.T) {
	s := open(t, limits(3, 3))
	// 서비스를 모두 다르게 해 서비스별 상한이 대신 걸리지 않게 함
	r := ingestDoc(t, s, doc(get("e", "/a"), get("d", "/a"), get("c", "/a"), get("b", "/a"), get("a", "/a")))
	if r.Accepted != 3 || r.KeyLimit != 2 {
		t.Fatalf("report = %+v", r)
	}
	if got := routes(merged(t, s)); got != "c/a d/a e/a" {
		t.Fatalf("남은 키 = %s, 입력 순서 앞 3개가 아님", got)
	}
}

func TestIngestKeyLimitPerService(t *testing.T) {
	s := open(t, limits(10, 2))
	r := ingestDoc(t, s, doc(get("x", "/a"), get("x", "/b"), get("x", "/c"), get("y", "/a")))
	if r.KeyLimit != 1 || r.Accepted != 3 {
		t.Fatalf("report = %+v", r)
	}
	if got := routes(merged(t, s)); got != "x/a x/b y/a" {
		t.Fatalf("남은 키 = %s", got)
	}
}

func TestIngestKeyLimitAcrossCalls(t *testing.T) {
	for name, cfg := range map[string]Config{"window": limits(2, 2), "service": limits(10, 2)} {
		s := open(t, cfg)
		ingestDoc(t, s, doc(get("x", "/a"), get("x", "/b")))
		r := ingestDoc(t, s, doc(get("x", "/c")))
		if r.KeyLimit != 1 || len(merged(t, s)) != 2 {
			t.Errorf("%s: report = %+v, 키 %s", name, r, routes(merged(t, s)))
		}
	}
}

func TestIngestKeyLimitKeepsExistingKeys(t *testing.T) {
	s := open(t, limits(1, 1))
	ingestDoc(t, s, doc(get("x", "/a")))
	r := ingestDoc(t, s, doc(get("x", "/b"), get("x", "/a")))
	got := merged(t, s)
	if r.Accepted != 1 || len(got) != 1 || got[0].Requests != 2 {
		t.Fatalf("report = %+v, merged = %+v", r, got)
	}
}

func TestIngestRejectsRawRoute(t *testing.T) {
	for _, raw := range []string{"/orders/98765432", "/x/{id/98765432}"} {
		path := filepath.Join(t.TempDir(), "s.db")
		s := openAt(t, path, DefaultConfig())
		r := ingestDoc(t, s, doc(get("x", raw)))
		if r.RawRoute != 1 || r.Accepted != 0 || len(merged(t, s)) != 0 {
			t.Fatalf("%s: report = %+v, merged = %+v", raw, r, merged(t, s))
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
			if bytes.Contains(b, []byte("98765432")) {
				t.Errorf("%s: %s에 원시 경로가 남음", raw, filepath.Base(f))
			}
		}
	}
}

func TestIngestDoesNotFallBackToPath(t *testing.T) {
	s := open(t, DefaultConfig())
	d := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"x"}}]},"scopeSpans":[{"spans":[`+
		`{"name":"/orders/{id}","kind":2,"startTimeUnixNano":"%[1]d","endTimeUnixNano":"%[1]d","attributes":[`+
		`{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"url.path","value":{"stringValue":"/a"}},`+
		`{"key":"http.target","value":{"stringValue":"/a"}}]}]}]}]}`, hour.UnixNano())
	if r := ingestDoc(t, s, d); r.NoRoute != 1 || r.Accepted != 0 || len(merged(t, s)) != 0 {
		t.Fatalf("report = %+v", r)
	}
}

func TestIngestSameDocumentTwice(t *testing.T) {
	s := open(t, DefaultConfig())
	first := doc(get("x", "/a"))
	ingestDoc(t, s, first)
	r := ingestDoc(t, s, first+"\n"+doc(get("x", "/b"))+"\n")
	if r.Documents != 2 || r.DuplicateDocuments != 1 || r.Spans != 1 {
		t.Fatalf("report = %+v", r)
	}
	snap, err := s.Snapshot(t.Context(), hour, hour.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if a := snap.Windows[0]; a.Requests != 1 || a.Revision != 1 {
		t.Fatalf("첫 줄의 키가 바뀜: %+v", a)
	}
}

func TestPruneKeepsDuplicateGuard(t *testing.T) {
	cfg := DefaultConfig()
	s := open(t, cfg)
	t0 := hour.Add(-time.Minute) // 00:59
	d := doc(span{service: "x", method: "GET", route: "/a", end: t0.Add(cfg.FutureSkew - time.Minute)})
	ingestAt(t, s, d, t0)

	// span은 아직 받을 수 있는 시각이라 문서 기록이 남아 있어야 함
	later := t0.Add(cfg.Retention)
	if n, err := s.Prune(t.Context(), later); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if r := ingestAt(t, s, d, later); r.DuplicateDocuments != 1 || r.Accepted != 0 {
		t.Fatalf("report = %+v", r)
	}

	// 창이 보관 기간을 지나면 창과 문서 기록을 지우고, 다시 넣은 span은 TooOld
	after := hour.Add(time.Hour).Add(cfg.Retention)
	if n, err := s.Prune(t.Context(), after); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if r := ingestAt(t, s, d, after); r.TooOld != 1 || r.DuplicateDocuments != 0 {
		t.Fatalf("report = %+v", r)
	}
	snap, err := s.Snapshot(t.Context(), hour, hour.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Windows) != 0 || snap.Stats[0].Received != 0 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestSnapshotRejectsTruncatedSketch(t *testing.T) {
	s := open(t, DefaultConfig())
	var spans []span
	for i := 1; i <= 500; i++ {
		v := get("x", "/a")
		v.dur = time.Duration(i) * time.Millisecond
		spans = append(spans, v)
	}
	ingestDoc(t, s, doc(spans...))
	var intact []byte
	if err := s.db.QueryRowContext(t.Context(), "SELECT sketch FROM endpoint_window").Scan(&intact); err != nil {
		t.Fatal(err)
	}
	// 같은 500건을 다른 상대 오차로 만든 스케치. 건수는 맞고 매핑만 다름
	other, err := ddsketch.LogUnboundedDenseDDSketch(0.02)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.AddWithCount(1, 500); err != nil {
		t.Fatal(err)
	}
	var mismatched []byte
	other.Encode(&mismatched, false)
	broken := map[string][]byte{"other_mapping": mismatched}
	// 자른 길이에 따라 디코더가 오류를 내기도, 오류 없이 더 적은 건수를 돌려주기도 함
	for cut := 1; cut <= 8; cut++ {
		broken[fmt.Sprintf("cut_%d", cut)] = intact[:len(intact)-cut]
	}
	for name, blob := range broken {
		if _, err := s.db.ExecContext(t.Context(), "UPDATE endpoint_window SET sketch = ?", blob); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Snapshot(t.Context(), hour, hour.Add(time.Hour)); !errors.Is(err, ErrCorruptSketch) {
			t.Errorf("%s: Snapshot err = %v", name, err)
		}
		if _, err := s.Merged(t.Context(), hour, hour.Add(time.Hour)); !errors.Is(err, ErrCorruptSketch) {
			t.Errorf("%s: Merged err = %v", name, err)
		}
		if _, err := s.IngestOTLP(t.Context(), strings.NewReader(doc(get("x", "/a"), get("x", "/b"))), now); !errors.Is(err, ErrCorruptSketch) {
			t.Errorf("%s: IngestOTLP err = %v", name, err)
		}
	}
	var rows int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM endpoint_window").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("롤백 뒤 행 %d, %v", rows, err)
	}
}

func TestIngestRollsBackOnBadLine(t *testing.T) {
	s := open(t, DefaultConfig())
	good := doc(get("x", "/a"))
	r, err := s.IngestOTLP(t.Context(), strings.NewReader(good+"\n{broken\n"), now)
	if !errors.Is(err, ErrBadDocument) || r != (Report{}) || !strings.Contains(err.Error(), "2번째 줄") {
		t.Fatalf("report = %+v, err = %v", r, err)
	}
	if len(merged(t, s)) != 0 {
		t.Fatal("첫 줄이 저장됨")
	}
	if r := ingestDoc(t, s, good+"\n"+doc(get("x", "/b"))); r.Accepted != 2 {
		t.Fatalf("report = %+v", r)
	}
}

func durations(ms ...int) string {
	var spans []span
	for _, m := range ms {
		v := get("x", "/a")
		v.dur = time.Duration(m) * time.Millisecond
		spans = append(spans, v)
	}
	return doc(spans...)
}

func TestQuantilesWithinRelativeAccuracy(t *testing.T) {
	s := open(t, DefaultConfig())
	ms := make([]int, 1000)
	for i := range ms {
		ms[i] = i + 1
	}
	rand.Shuffle(len(ms), func(i, j int) { ms[i], ms[j] = ms[j], ms[i] })
	ingestDoc(t, s, durations(ms...))
	got := merged(t, s)[0]
	// floor(q×999)번째 값(0부터): 500, 990
	within(t, got.P50, 500)
	within(t, got.P99, 990)
}

func TestMergedMatchesSingleSketch(t *testing.T) {
	split, single := open(t, DefaultConfig()), open(t, DefaultConfig())
	var all, apart []span
	for i := 1; i <= 300; i++ {
		v := get("x", "/a")
		v.dur = time.Duration(i*i) * time.Microsecond
		all = append(all, v)
		v.end = v.end.Add(time.Duration(i%3) * time.Hour)
		apart = append(apart, v)
	}
	ingestDoc(t, single, doc(all...))
	ingestDoc(t, split, doc(apart...))
	a, b := merged(t, single)[0], merged(t, split)[0]
	if a.Hours != 1 || b.Hours != 3 {
		t.Fatal(a.Hours, b.Hours)
	}
	b.Hours = 1
	if a != b {
		t.Fatalf("병합 %+v, 한 창 %+v", b, a)
	}
}

func TestMergedIsNotAverageOfHourlyP50(t *testing.T) {
	s := open(t, DefaultConfig())
	var spans []span
	for range 99 {
		v := get("x", "/a")
		v.dur = 10 * time.Millisecond
		spans = append(spans, v)
	}
	v := get("x", "/a")
	v.end, v.dur = v.end.Add(time.Hour), time.Second
	ingestDoc(t, s, doc(append(spans, v)...))
	within(t, merged(t, s)[0].P50, 10)
}

func TestIngestAssignsWindowByEndTime(t *testing.T) {
	s := open(t, DefaultConfig())
	a, b := get("x", "/a"), get("x", "/b")
	a.end, b.end = hour, hour.Add(-time.Nanosecond)
	ingestDoc(t, s, doc(a, b))
	snap, err := s.Snapshot(t.Context(), hour.Add(-time.Hour), hour.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w := snap.Windows
	if len(w) != 2 || w[0].Route != "/b" || !w[0].Start.Equal(hour.Add(-time.Hour)) || w[1].Route != "/a" || !w[1].Start.Equal(hour) {
		t.Fatalf("windows = %+v", w)
	}
}

func TestIngestRejectsBadTimes(t *testing.T) {
	cfg := DefaultConfig()
	at := func(end time.Time, dur time.Duration) string {
		v := get("x", "/a")
		v.end, v.dur = end, dur
		return doc(v)
	}
	zero := strings.Replace(at(hour, 0), fmt.Sprintf(`"startTimeUnixNano":"%d"`, hour.UnixNano()), `"startTimeUnixNano":"0"`, 1)
	overflow := strings.Replace(at(hour, 0), fmt.Sprintf(`"endTimeUnixNano":"%d"`, hour.UnixNano()), `"endTimeUnixNano":"9223372036854775808"`, 1)
	for name, c := range map[string]struct {
		doc  string
		want Report
	}{
		"reversed": {at(hour, -time.Second), Report{BadTime: 1}},
		"zero":     {zero, Report{BadTime: 1}},
		"overflow": {overflow, Report{BadTime: 1}},
		"old":      {at(now.Add(-cfg.Retention-time.Nanosecond), 0), Report{TooOld: 1}},
		"oldest":   {at(now.Add(-cfg.Retention), 0), Report{Accepted: 1}},
		"future":   {at(now.Add(cfg.FutureSkew+time.Nanosecond), 0), Report{TooNew: 1}},
		"skew":     {at(now.Add(cfg.FutureSkew), 0), Report{Accepted: 1}},
	} {
		c.want.Documents, c.want.Spans = 1, 1
		if got := ingestDoc(t, open(t, cfg), c.doc); got != c.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestReportCountsAddUp(t *testing.T) {
	s := open(t, limits(1, 1))
	dup := get("x", "/a")
	d := doc(dup, get("x", "/b"), get("", "/a"), get("x", "/1"))
	lines := d + "\n" + doc(dup) // 둘째 문서의 spanId를 첫 span의 것으로 바꿈
	repeated := strings.Replace(lines, fmt.Sprintf(`"spanId":"%d"`, lastSpanID), fmt.Sprintf(`"spanId":"%d"`, lastSpanID-4), 1)
	r := ingestDoc(t, s, repeated+"\n"+cacheDoc(item(true, 1)))
	sum := r.NotServer + r.DuplicateSpans + r.BadTime + r.TooOld + r.TooNew +
		r.NoService + r.NoRoute + r.RawRoute + r.NoMethod + r.KeyLimit + r.Accepted
	if r.Spans != 6 || sum != r.Spans || r.NotServer != 1 || r.Cache.Accepted != 1 || r.DuplicateSpans != 1 || r.KeyLimit != 1 || r.NoService != 1 || r.RawRoute != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestOpenRejectsMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s?%.db")
	s := openAt(t, path, DefaultConfig())
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	cfg := DefaultConfig()
	cfg.RelativeAccuracy = 0.02
	if _, err := Open(t.Context(), path, cfg); !errors.Is(err, ErrAccuracyMismatch) {
		t.Errorf("err = %v", err)
	}
	if _, err := s.db.ExecContext(t.Context(), fmt.Sprintf("PRAGMA user_version = %d", len(steps)+1)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path, DefaultConfig()); !errors.Is(err, ErrSchemaVersion) {
		t.Errorf("err = %v", err)
	}
}

// v1은 캐시 표가 없던 때의 저장소 파일을 만든다.
func v1(t *testing.T, extra ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sqlitedb.Open(t.Context(), path, steps[:1], (&Store{cfg: DefaultConfig()}).checkMeta)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range extra {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenUpgradesV1(t *testing.T) {
	path := v1(t, "INSERT INTO window_stats (window_start, received, accepted) VALUES (0, 1, 1)")
	s := openAt(t, path, DefaultConfig())
	var version, rows int
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatal(version, err)
	}
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM window_stats").Scan(&rows); err != nil || rows != 1 {
		t.Fatal("옛 자료", rows, err)
	}
	if r := ingestDoc(t, s, cacheDoc(item(true, 1))); r.Cache.Accepted != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestOpenUpgradeRollsBack(t *testing.T) {
	// v2의 둘째 표와 이름이 같은 표를 두어 첫 표를 만든 뒤에 실패하게 한다.
	path := v1(t, "CREATE TABLE cache_stats (a)")
	if _, err := Open(t.Context(), path, DefaultConfig()); err == nil {
		t.Fatal("올리기가 성공함")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version, created int
	if err := db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		t.Fatal(version, err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name = 'cache_window'").Scan(&created); err != nil || created != 0 {
		t.Fatal(created, err)
	}
}

func TestOpenLeavesForeignFileUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "other.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE other (a)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path, DefaultConfig()); !errors.Is(err, ErrSchemaVersion) {
		t.Fatalf("err = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("거부한 파일이 바뀜", err)
	}
}

func TestOpenRejectsBadConfig(t *testing.T) {
	for i, edit := range []func(*Config){
		func(c *Config) { c.RelativeAccuracy = 0 },
		func(c *Config) { c.RelativeAccuracy = 1 },
		func(c *Config) { c.RelativeAccuracy = math.NaN() },
		func(c *Config) { c.MaxKeysPerWindow = 0 },
		func(c *Config) { c.MaxKeysPerService = 0 },
		func(c *Config) { c.MaxKeysPerService = c.MaxKeysPerWindow + 1 },
		func(c *Config) { c.Retention = time.Minute },
		func(c *Config) { c.FutureSkew = -1 },
		func(c *Config) { c.MaxDocumentBytes = 0 },
	} {
		cfg := DefaultConfig()
		edit(&cfg)
		path := filepath.Join(t.TempDir(), "s.db")
		if _, err := Open(t.Context(), path, cfg); !errors.Is(err, ErrBadConfig) {
			t.Errorf("%d: err = %v", i, err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%d: 파일이 생김", i)
		}
	}
}

func TestIngestConcurrentStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	stores := []*Store{openAt(t, path, DefaultConfig()), openAt(t, path, DefaultConfig())}
	const rounds = 20
	var docs [2][rounds]string
	for i := range docs {
		for j := range docs[i] {
			docs[i][j] = doc(get("x", "/a"))
		}
	}
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Go(func() {
			for _, d := range docs[i] {
				if _, err := s.IngestOTLP(context.Background(), strings.NewReader(d), now); err != nil {
					t.Error(err)
					return
				}
				if _, err := s.Merged(context.Background(), hour, hour.Add(time.Hour)); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if got := merged(t, stores[0]); len(got) != 1 || got[0].Requests != 2*rounds {
		t.Fatalf("merged = %+v", got)
	}
}

func TestCollectRuns(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "s.db"), DefaultConfig())
	day := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	runs := func() (int, time.Time) {
		t.Helper()
		n, last, err := s.CollectRuns(t.Context(), day, day.Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return n, last
	}
	if n, last := runs(); n != 0 || !last.IsZero() {
		t.Fatalf("빈 저장소: %d %s", n, last)
	}
	latest := day.Add(25 * time.Hour)
	// 같은 시각의 두 번째 표시는 한 번이다. 마지막 성공은 범위 밖이어도 돌려준다.
	for _, at := range []time.Time{day.Add(-time.Second), day, day, day.Add(time.Hour), latest} {
		if err := s.MarkCollected(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	if n, last := runs(); n != 2 || !last.Equal(latest) {
		t.Errorf("%d %s", n, last)
	}
}

func TestPruneKeepsLastCollectRun(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "s.db"), DefaultConfig())
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	old := now.Add(-DefaultConfig().Retention - time.Hour)
	for _, at := range []time.Time{old.Add(-time.Hour), old} {
		if err := s.MarkCollected(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		if _, err := s.Prune(t.Context(), now); err != nil {
			t.Fatal(err)
		}
		n, _, err := s.CollectRuns(t.Context(), time.Unix(0, 0), now)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 1 {
		t.Fatalf("마지막 행: %d", n)
	}
	if err := s.MarkCollected(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	// 새 성공이 생기면 옛 마지막 행도 지운다.
	n, _, err := s.CollectRuns(t.Context(), time.Unix(0, 0), now.Add(time.Hour))
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, err := s.Prune(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if n, _, err := s.CollectRuns(t.Context(), time.Unix(0, 0), now.Add(time.Hour)); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestOpenReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	at := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	if err := openAt(t, path, DefaultConfig()).MarkCollected(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	s, err := OpenReadOnly(t.Context(), path, DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if n, last, err := s.CollectRuns(t.Context(), at, at.Add(time.Hour)); err != nil || n != 1 || !last.Equal(at) {
		t.Error(n, last, err)
	}
	if _, err := s.Snapshot(t.Context(), at, at.Add(time.Hour)); err != nil {
		t.Error(err)
	}
	if err := s.MarkCollected(t.Context(), at.Add(time.Minute)); err == nil {
		t.Error("쓰기 성공")
	}
	other := DefaultConfig()
	other.RelativeAccuracy = 0.05
	if _, err := OpenReadOnly(t.Context(), path, other); !errors.Is(err, ErrAccuracyMismatch) {
		t.Errorf("상대 오차: %v", err)
	}
	if _, err := OpenReadOnly(t.Context(), v1(t), DefaultConfig()); !errors.Is(err, ErrSchemaVersion) {
		t.Errorf("옛 스키마: %v", err)
	}
}
