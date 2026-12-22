package sketch

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"
	"github.com/bot-loop/ops-board/internal/otlp"
)

// Report는 IngestOTLP 한 번의 결과다. Spans는 NotServer부터 Accepted까지의 합과 같다.
type Report struct {
	Documents, DuplicateDocuments                    int64 // Documents는 읽은 문서 줄 전체, 그중 건너뛴 것이 DuplicateDocuments
	Spans                                            int64 // 새 문서에서 읽은 span
	NotServer, DuplicateSpans                        int64
	BadTime, TooOld, TooNew                          int64
	NoService, NoRoute, RawRoute, NoMethod, KeyLimit int64
	Accepted                                         int64
	// Cache는 캐시 span의 판정이다. 캐시 span은 위에서 NotServer로도 센다.
	Cache CacheReport
	// EmptyDocuments는 span이 하나도 없는 새 문서다.
	EmptyDocuments int64
}

type spanID struct{ trace, span string }

type delta struct {
	sketch           *ddsketch.DDSketch
	requests, errors int64
}

// openWindow는 이번 호출이 건드리는 시간 창 하나의 상태다.
type openWindow struct {
	stats      WindowStats
	keys       map[Key]bool   // DB에 있는 키와 이번 호출이 넣을 키
	perService map[string]int // keys의 서비스별 수
	pending    map[Key]*delta
}

type ingest struct {
	s       *Store
	tx      *sql.Tx
	now     time.Time
	report  Report
	seen    map[spanID]bool
	windows map[int64]*openWindow
	// 캐시 span은 서버 span의 중복 확인과 창을 건드리지 않는다.
	cacheSeen    map[spanID]bool
	cacheWindows map[int64]*cacheWindow
}

// IngestOTLP는 r 전체를 트랜잭션 하나로 넣는다. 오류면 아무것도 저장하지 않고 빈 Report를 돌려준다.
func (s *Store) IngestOTLP(ctx context.Context, r io.Reader, now time.Time) (Report, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Report{}, fmt.Errorf("sketch: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	in := &ingest{s: s, tx: tx, now: now, seen: map[spanID]bool{}, windows: map[int64]*openWindow{},
		cacheSeen: map[spanID]bool{}, cacheWindows: map[int64]*cacheWindow{}}
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return Report{}, fmt.Errorf("sketch: 수집 중단: %w", err)
		}
		line, err := readLine(br, s.cfg.MaxDocumentBytes)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Report{}, fmt.Errorf("sketch: %d번째 줄: %w", n, err)
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if err := in.document(ctx, line); err != nil {
			return Report{}, fmt.Errorf("sketch: %d번째 줄: %w", n, err)
		}
	}
	if err := in.save(ctx); err != nil {
		return Report{}, err
	}
	if err := in.saveCache(ctx); err != nil {
		return Report{}, err
	}
	if err := tx.Commit(); err != nil {
		return Report{}, fmt.Errorf("sketch: 수집 커밋: %w", err)
	}
	return in.report, nil
}

// readLine은 줄 끝을 뺀 한 줄을 돌려준다. 상한을 넘으면 끝까지 읽지 않고 멈춘다.
func readLine(br *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk...)
		body := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		if len(body) > limit {
			return nil, ErrDocumentTooLarge
		}
		switch {
		case err == nil:
			return body, nil
		case errors.Is(err, io.EOF) && len(line) > 0:
			return body, nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return nil, err
		}
	}
}

func (in *ingest) document(ctx context.Context, line []byte) error {
	in.report.Documents++
	sum := sha256.Sum256(line)
	res, err := in.tx.ExecContext(ctx,
		"INSERT INTO ingested_document (sha256, ingested_at) VALUES (?, ?) ON CONFLICT DO NOTHING", sum[:], in.now.Unix())
	if err != nil {
		return fmt.Errorf("문서 기록: %w", err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("문서 기록: %w", err)
	}
	if inserted == 0 {
		in.report.DuplicateDocuments++
		return nil
	}
	resources, err := otlp.Parse(line)
	if err != nil {
		return err
	}
	before := in.report.Spans
	for _, rs := range resources {
		service, hasService := serviceName(rs.Resource.Attributes)
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				if err := in.span(ctx, service, hasService, sp); err != nil {
					return err
				}
			}
		}
	}
	if in.report.Spans == before {
		in.report.EmptyDocuments++
	}
	return nil
}

// span은 설계 문서 「span 하나의 판정 순서」대로 판정한다. 앞에서 걸리면 뒤를 보지 않는다.
func (in *ingest) span(ctx context.Context, service string, hasService bool, sp otlp.Span) error {
	in.report.Spans++
	if !isServer(sp) {
		in.report.NotServer++
		if isCache(sp) {
			return in.cacheSpan(ctx, service, hasService, sp)
		}
		return nil
	}
	if sp.TraceID != "" && sp.SpanID != "" {
		id := spanID{sp.TraceID, sp.SpanID}
		if in.seen[id] {
			in.report.DuplicateSpans++
			return nil
		}
		in.seen[id] = true
	}
	start, end, ok := sp.Times()
	if !ok {
		in.report.BadTime++
		return nil
	}
	ended := time.Unix(0, end)
	if ended.Before(in.now.Add(-in.s.cfg.Retention)) {
		in.report.TooOld++
		return nil
	}
	if ended.After(in.now.Add(in.s.cfg.FutureSkew)) {
		in.report.TooNew++
		return nil
	}

	w, err := in.window(ctx, ended.UTC().Truncate(time.Hour))
	if err != nil {
		return err
	}
	w.stats.Received++
	if !hasService {
		w.stats.NoService++
		return nil
	}
	route, ok := otlp.String(sp.Attributes, "http.route")
	if !ok {
		w.stats.NoRoute++
		return nil
	}
	if CheckRoute(route) != nil {
		w.stats.RawRoute++
		return nil
	}
	method, ok := method(sp)
	if !ok {
		w.stats.NoMethod++
		return nil
	}
	key := Key{Service: service, Method: method, Route: route}
	if !w.keys[key] {
		if len(w.keys) >= in.s.cfg.MaxKeysPerWindow || w.perService[service] >= in.s.cfg.MaxKeysPerService {
			w.stats.KeyLimit++
			return nil
		}
		w.add(key)
	}
	d := w.pending[key]
	if d == nil {
		d = &delta{sketch: in.s.newSketch()}
		w.pending[key] = d
	}
	if err := d.sketch.Add(float64(end-start) / 1e6); err != nil {
		return fmt.Errorf("스케치 누적: %w", err)
	}
	d.requests++
	if isError(sp) {
		d.errors++
	}
	w.stats.Accepted++
	return nil
}

func (w *openWindow) add(k Key) {
	w.keys[k] = true
	w.perService[k.Service]++
}

func (in *ingest) window(ctx context.Context, start time.Time) (*openWindow, error) {
	if w := in.windows[start.Unix()]; w != nil {
		return w, nil
	}
	w := &openWindow{stats: WindowStats{Start: start}, keys: map[Key]bool{}, perService: map[string]int{}, pending: map[Key]*delta{}}
	rows, err := in.tx.QueryContext(ctx, "SELECT service, method, route FROM endpoint_window WHERE window_start = ?", start.Unix())
	if err != nil {
		return nil, fmt.Errorf("기존 키 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k Key
		if err := rows.Scan(&k.Service, &k.Method, &k.Route); err != nil {
			return nil, fmt.Errorf("기존 키 읽기: %w", err)
		}
		w.add(k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("기존 키 읽기: %w", err)
	}
	in.windows[start.Unix()] = w
	return w, nil
}

// save는 모은 값을 기존 행에 합쳐 쓰고 창 통계를 Report에 더한다.
func (in *ingest) save(ctx context.Context) error {
	for start, w := range in.windows {
		for k, d := range w.pending {
			if err := in.saveKey(ctx, start, k, d); err != nil {
				return err
			}
		}
		st := w.stats
		if _, err := in.tx.ExecContext(ctx, `INSERT INTO window_stats
			(window_start, received, accepted, no_service, no_route, raw_route, no_method, key_limit)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (window_start) DO UPDATE SET
			received = received + excluded.received, accepted = accepted + excluded.accepted,
			no_service = no_service + excluded.no_service, no_route = no_route + excluded.no_route,
			raw_route = raw_route + excluded.raw_route, no_method = no_method + excluded.no_method,
			key_limit = key_limit + excluded.key_limit`,
			start, st.Received, st.Accepted, st.NoService, st.NoRoute, st.RawRoute, st.NoMethod, st.KeyLimit); err != nil {
			return fmt.Errorf("sketch: 창 통계 저장: %w", err)
		}
		in.report.NoService += st.NoService
		in.report.NoRoute += st.NoRoute
		in.report.RawRoute += st.RawRoute
		in.report.NoMethod += st.NoMethod
		in.report.KeyLimit += st.KeyLimit
		in.report.Accepted += st.Accepted
	}
	return nil
}

func (in *ingest) saveKey(ctx context.Context, start int64, k Key, d *delta) error {
	var requests, errorCount, revision int64
	var blob []byte
	err := in.tx.QueryRowContext(ctx, `SELECT request_count, error_count, revision, sketch FROM endpoint_window
		WHERE window_start = ? AND service = ? AND method = ? AND route = ?`, start, k.Service, k.Method, k.Route).
		Scan(&requests, &errorCount, &revision, &blob)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("sketch: 기존 행 읽기: %w", err)
	default:
		old, err := in.s.decodeSketch(blob, requests, start)
		if err != nil {
			return err
		}
		if err := d.sketch.MergeWith(old); err != nil {
			return fmt.Errorf("sketch: 스케치 병합: %w", err)
		}
	}
	var encoded []byte
	d.sketch.Encode(&encoded, false)
	if _, err := in.tx.ExecContext(ctx, `INSERT OR REPLACE INTO endpoint_window
		(window_start, service, method, route, request_count, error_count, revision, sketch)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		start, k.Service, k.Method, k.Route, requests+d.requests, errorCount+d.errors, revision+1, encoded); err != nil {
		return fmt.Errorf("sketch: 창 저장: %w", err)
	}
	return nil
}
