package candidate

// 주간 보고가 쓰는 기준값과 되돌아온 수다. 계약은 docs/design/v0.2.md의 #13 절에 있다.

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Baseline은 이슈가 생기기 전 구간의 값이다. 집계 보관 기간이 지나도 비교할 수 있게 남긴다.
type Baseline struct {
	Fingerprint, Ref string
	CreatedAt        time.Time // 이슈 생성 시각
	P50MS            *float64  // 요청이 없으면 nil
	Requests         int64
	Days             int // 기준선 구간의 일수
}

// SaveBaselines는 처음 저장한 값을 남긴다. 같은 지문과 참조가 이미 있으면 바꾸지 않는다.
// 이미 있는 값의 요청이 0건이면 새 값으로 바꾼다.
func (s *Store) SaveBaselines(ctx context.Context, list []Baseline) error {
	return s.update(ctx, func(tx *sql.Tx) error {
		for _, b := range list {
			if _, err := tx.ExecContext(ctx, `INSERT INTO issue_baseline (fingerprint, ref, created_at, p50_ms, requests, days)
				VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (fingerprint, ref) DO UPDATE
				SET created_at = excluded.created_at, p50_ms = excluded.p50_ms, requests = excluded.requests, days = excluded.days
				WHERE issue_baseline.requests = 0`,
				b.Fingerprint, b.Ref, b.CreatedAt.Unix(), b.P50MS, b.Requests, b.Days); err != nil {
				return fmt.Errorf("candidate: 기준값 저장: %w", err)
			}
		}
		return nil
	})
}

// Baselines는 저장한 기준값 전부다. 지문, 참조 순서다.
func (s *Store) Baselines(ctx context.Context) ([]Baseline, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT fingerprint, ref, created_at, p50_ms, requests, days
		FROM issue_baseline ORDER BY fingerprint, ref`)
	if err != nil {
		return nil, fmt.Errorf("candidate: 기준값 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Baseline
	for rows.Next() {
		var b Baseline
		var created int64
		if err := rows.Scan(&b.Fingerprint, &b.Ref, &created, &b.P50MS, &b.Requests, &b.Days); err != nil {
			return nil, fmt.Errorf("candidate: 기준값 읽기: %w", err)
		}
		b.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("candidate: 기준값 읽기: %w", err)
	}
	return out, nil
}

// Returned는 판정 날짜가 first~last(2006-01-02)인 이력에서 되돌아온 후보의 수다.
// 같은 날짜의 재판정이 취소한 되돌아옴은 세지 않는다.
// 로그 후보의 거절 만료는 되돌아온 것으로 세고, 느린 곳의 거절 만료는 세지 않는다(return_count와 같음).
func (s *Store) Returned(ctx context.Context, first, last string) (int, error) {
	args := []any{first, last, causeReturned, causeIssueClosed, causeReturnRestored}
	args = append(append(args, returnCauses...), causeExpired, string(KindLogError))
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT e.fingerprint)
		FROM candidate_event e JOIN candidate c ON c.fingerprint = e.fingerprint
		WHERE e.date >= ? AND e.date <= ? AND ((e.cause IN (?, ?, ?) AND e.id IN (`+lastReturnEvents+` GROUP BY fingerprint, date))
		OR (e.cause = ? AND c.kind = ?))`, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("candidate: 되돌아온 수 읽기: %w", err)
	}
	return n, nil
}
