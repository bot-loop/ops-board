package sketch

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"
)

// Key는 누적 단위다.
type Key struct{ Service, Method, Route string }

// Aggregate는 키 하나의 집계다.
type Aggregate struct {
	Key
	Requests, Errors int64
	P50, P99         float64 // ms, 반올림 전
	Hours            int     // 이 키의 자료가 있는 창 수
}

// Window는 시간 창 하나의 키별 집계다.
type Window struct {
	Aggregate           // Hours는 1
	Start     time.Time // UTC. 끝은 Start+1시간
	Revision  int64
}

// WindowStats는 시간 창 하나에 들어온 서버 span의 판정 결과다.
type WindowStats struct {
	Start                                            time.Time
	Received, Accepted                               int64
	NoService, NoRoute, RawRoute, NoMethod, KeyLimit int64
}

// Snapshot은 범위의 창 통계와 키별 집계다.
type Snapshot struct {
	RelativeAccuracy float64
	Stats            []WindowStats // 범위의 모든 시간. 자료가 없는 시간은 0으로 채운 행
	Windows          []Window      // 시작, 서비스, 메서드, 라우트의 바이트 순서
}

type row struct {
	Key
	start, requests, errors, revision int64
	sketch                            *ddsketch.DDSketch
}

// scanWindows는 [from, to)의 행을 order 순서로 읽어 넘긴다. 깨진 행은 건너뛰지 않고 오류로 끝낸다.
func (s *Store) scanWindows(ctx context.Context, tx *sql.Tx, from, to time.Time, order string, fn func(row) error) error {
	rows, err := tx.QueryContext(ctx, `SELECT window_start, service, method, route, request_count, error_count, revision, sketch
		FROM endpoint_window WHERE window_start >= ? AND window_start < ? ORDER BY `+order, from.Unix(), to.Unix())
	if err != nil {
		return fmt.Errorf("sketch: 창 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r row
		var blob []byte
		if err := rows.Scan(&r.start, &r.Service, &r.Method, &r.Route, &r.requests, &r.errors, &r.revision, &blob); err != nil {
			return fmt.Errorf("sketch: 창 읽기: %w", err)
		}
		if r.sketch, err = s.decodeSketch(blob, r.requests, r.start); err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sketch: 창 읽기: %w", err)
	}
	return nil
}

func aggregate(k Key, d *ddsketch.DDSketch, requests, errorCount int64, hours int) (Aggregate, error) {
	q, err := d.GetValuesAtQuantiles([]float64{0.5, 0.99})
	if err != nil {
		return Aggregate{}, fmt.Errorf("sketch: 분위수 계산: %w", err)
	}
	return Aggregate{Key: k, Requests: requests, Errors: errorCount, P50: q[0], P99: q[1], Hours: hours}, nil
}

// readTx는 쓰기 잠금을 잡지 않는 읽기 트랜잭션을 연다.
func (s *Store) readTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("sketch: 읽기 트랜잭션 시작: %w", err)
	}
	return tx, nil
}

// Snapshot은 창 통계와 키별 집계를 같은 읽기 트랜잭션에서 읽는다.
func (s *Store) Snapshot(ctx context.Context, from, to time.Time) (Snapshot, error) {
	if err := checkRange(from, to); err != nil {
		return Snapshot{}, err
	}
	tx, err := s.readTx(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	defer func() { _ = tx.Rollback() }()

	snap := Snapshot{RelativeAccuracy: s.cfg.RelativeAccuracy}
	for t := from.UTC(); t.Before(to); t = t.Add(time.Hour) {
		snap.Stats = append(snap.Stats, WindowStats{Start: t})
	}
	rows, err := tx.QueryContext(ctx, `SELECT window_start, received, accepted, no_service, no_route, raw_route, no_method, key_limit
		FROM window_stats WHERE window_start >= ? AND window_start < ?`, from.Unix(), to.Unix())
	if err != nil {
		return Snapshot{}, fmt.Errorf("sketch: 창 통계 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var start int64
		var st WindowStats
		if err := rows.Scan(&start, &st.Received, &st.Accepted, &st.NoService, &st.NoRoute, &st.RawRoute, &st.NoMethod, &st.KeyLimit); err != nil {
			return Snapshot{}, fmt.Errorf("sketch: 창 통계 읽기: %w", err)
		}
		st.Start = time.Unix(start, 0).UTC()
		snap.Stats[(start-from.Unix())/3600] = st
	}
	if err := rows.Err(); err != nil {
		return Snapshot{}, fmt.Errorf("sketch: 창 통계 읽기: %w", err)
	}

	err = s.scanWindows(ctx, tx, from, to, "window_start, service, method, route", func(r row) error {
		a, err := aggregate(r.Key, r.sketch, r.requests, r.errors, 1)
		if err != nil {
			return err
		}
		snap.Windows = append(snap.Windows, Window{Aggregate: a, Start: time.Unix(r.start, 0).UTC(), Revision: r.revision})
		return nil
	})
	if err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// Range는 [From, To) 구간이다. 두 끝은 UTC 정시다.
type Range struct{ From, To time.Time }

// Merged는 [from, to)의 창을 키마다 하나로 병합한다. 일·주 단위와 업무 시간대에 쓴다.
func (s *Store) Merged(ctx context.Context, from, to time.Time) ([]Aggregate, error) {
	return s.MergedRanges(ctx, []Range{{From: from, To: to}})
}

// MergedRanges는 여러 구간의 창을 키마다 하나로 병합해 서비스, 메서드, 라우트 순서로 돌려준다.
// 끊긴 구간(여러 날의 업무 시간대)의 분위수를 낼 때 쓴다. 구간은 시각 순서이고 겹치면 ErrBadRange다.
func (s *Store) MergedRanges(ctx context.Context, ranges []Range) ([]Aggregate, error) {
	for i, r := range ranges {
		if err := checkRange(r.From, r.To); err != nil {
			return nil, err
		}
		// 겹친 구간은 같은 창을 두 번 센다.
		if i > 0 && r.From.Before(ranges[i-1].To) {
			return nil, fmt.Errorf("%w: 구간이 겹치거나 순서가 아님", ErrBadRange)
		}
	}
	tx, err := s.readTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	type merged struct {
		row
		hours int
	}
	byKey := map[Key]*merged{}
	for _, r := range ranges {
		err := s.scanWindows(ctx, tx, r.From, r.To, "window_start, service, method, route", func(r row) error {
			acc := byKey[r.Key]
			if acc == nil {
				byKey[r.Key] = &merged{row: r, hours: 1}
				return nil
			}
			if err := acc.sketch.MergeWith(r.sketch); err != nil {
				return fmt.Errorf("sketch: 스케치 병합: %w", err)
			}
			acc.requests += r.requests
			acc.errors += r.errors
			acc.hours++
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	keys := slices.SortedFunc(maps.Keys(byKey), func(a, b Key) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Method, b.Method), cmp.Compare(a.Route, b.Route))
	})
	var out []Aggregate
	for _, k := range keys {
		acc := byKey[k]
		a, err := aggregate(k, acc.sketch, acc.requests, acc.errors, acc.hours)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// CollectRuns는 [from, to)에 성공한 collect 수와, 범위와 무관한 마지막 성공 시각을 돌려준다. 성공이 없으면 zero다.
func (s *Store) CollectRuns(ctx context.Context, from, to time.Time) (count int, last time.Time, err error) {
	var latest sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE finished_at >= ? AND finished_at < ?), max(finished_at)
		FROM collect_run`, from.Unix(), to.Unix()).Scan(&count, &latest); err != nil {
		return 0, time.Time{}, fmt.Errorf("sketch: 수집 실행 읽기: %w", err)
	}
	if latest.Valid {
		last = time.Unix(latest.Int64, 0).UTC()
	}
	return count, last, nil
}
