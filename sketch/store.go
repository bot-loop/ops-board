package sketch

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"
	"github.com/DataDog/sketches-go/ddsketch/mapping"
	"github.com/DataDog/sketches-go/ddsketch/store"

	"github.com/bot-loop/ops-board/internal/sqlitedb"
)

//go:embed schema.sql
var schemaSQL string

//go:embed schema_v2.sql
var schemaV2SQL string

//go:embed schema_v3.sql
var schemaV3SQL string

// steps의 위치 i는 user_version i를 i+1로 올린다.
var steps = []string{schemaSQL, schemaV2SQL, schemaV3SQL}

// Store는 SQLite 파일 하나다. 여러 고루틴에서 써도 된다.
type Store struct {
	db      *sql.DB
	cfg     Config
	mapping mapping.IndexMapping
}

// newStore는 설정을 검사해 아직 파일을 열지 않은 Store를 만든다.
func newStore(cfg Config) (*Store, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	m, err := mapping.NewLogarithmicMapping(cfg.RelativeAccuracy)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadConfig, err)
	}
	return &Store{cfg: cfg, mapping: m}, nil
}

// Open은 파일이 없으면 만들고, 있으면 옛 스키마를 올린 뒤 상대 오차를 대조한다.
func Open(ctx context.Context, path string, cfg Config) (*Store, error) {
	s, err := newStore(cfg)
	if err != nil {
		return nil, err
	}
	s.db, err = sqlitedb.Open(ctx, path, steps, s.checkMeta)
	switch {
	case err == nil:
		return s, nil
	case errors.Is(err, sqlitedb.ErrSchema):
		return nil, fmt.Errorf("%w: %w", ErrSchemaVersion, err)
	default:
		return nil, fmt.Errorf("sketch: 저장소 열기: %w", err)
	}
}

// OpenReadOnly는 있는 파일을 읽기 전용으로 연다. 스키마 버전이 다르면 ErrSchemaVersion이다.
func OpenReadOnly(ctx context.Context, path string, cfg Config) (*Store, error) {
	s, err := newStore(cfg)
	if err != nil {
		return nil, err
	}
	s.db, err = sqlitedb.OpenReadOnly(ctx, path, len(steps))
	switch {
	case errors.Is(err, sqlitedb.ErrSchema):
		return nil, fmt.Errorf("%w: %w", ErrSchemaVersion, err)
	case err != nil:
		return nil, fmt.Errorf("sketch: 저장소 열기: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("sketch: 트랜잭션 시작: %w", err), s.db.Close())
	}
	err = s.checkMeta(ctx, tx, false)
	if err = errors.Join(err, tx.Rollback()); err != nil {
		return nil, errors.Join(fmt.Errorf("sketch: 저장소 열기: %w", err), s.db.Close())
	}
	return s, nil
}

// checkMeta는 새 DB에 상대 오차를 적고, 있던 DB는 설정과 대조한다.
func (s *Store) checkMeta(ctx context.Context, tx *sql.Tx, created bool) error {
	if created {
		if _, err := tx.ExecContext(ctx, "INSERT INTO meta (id, relative_accuracy) VALUES (1, ?)", s.cfg.RelativeAccuracy); err != nil {
			return fmt.Errorf("meta 저장: %w", err)
		}
		return nil
	}
	var accuracy float64
	if err := tx.QueryRowContext(ctx, "SELECT relative_accuracy FROM meta WHERE id = 1").Scan(&accuracy); err != nil {
		return fmt.Errorf("meta 읽기: %w", err)
	}
	if accuracy != s.cfg.RelativeAccuracy {
		return fmt.Errorf("%w: 저장 %v, 설정 %v", ErrAccuracyMismatch, accuracy, s.cfg.RelativeAccuracy)
	}
	return nil
}

// Close는 저장소를 닫는다.
func (s *Store) Close() error { return s.db.Close() }

// MarkCollected는 collect가 at에 성공했음을 남긴다. 새 문서가 없는 실행도 여기에 남는다.
func (s *Store) MarkCollected(ctx context.Context, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, "INSERT INTO collect_run (finished_at) VALUES (?) ON CONFLICT DO NOTHING", at.Unix()); err != nil {
		return fmt.Errorf("sketch: 수집 실행 저장: %w", err)
	}
	return nil
}

// Prune은 보관 기간이 지난 창과 문서 기록을 지우고 지운 endpoint_window 행 수를 돌려준다.
func (s *Store) Prune(ctx context.Context, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("sketch: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cutoff := now.Add(-s.cfg.Retention)
	res, err := tx.ExecContext(ctx, "DELETE FROM endpoint_window WHERE window_start + 3600 <= ?", cutoff.Unix())
	if err != nil {
		return 0, fmt.Errorf("sketch: 창 지우기: %w", err)
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sketch: 지운 행 수: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM window_stats WHERE window_start + 3600 <= ?", cutoff.Unix()); err != nil {
		return 0, fmt.Errorf("sketch: 창 통계 지우기: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM cache_window WHERE window_start + 3600 <= ?", cutoff.Unix()); err != nil {
		return 0, fmt.Errorf("sketch: 캐시 창 지우기: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM cache_stats WHERE window_start + 3600 <= ?", cutoff.Unix()); err != nil {
		return 0, fmt.Errorf("sketch: 캐시 창 통계 지우기: %w", err)
	}
	// 마지막 성공은 오래돼도 남겨 언제 멈췄는지 알 수 있게 한다.
	if _, err := tx.ExecContext(ctx, `DELETE FROM collect_run
		WHERE finished_at < ? AND finished_at < (SELECT max(finished_at) FROM collect_run)`, cutoff.Unix()); err != nil {
		return 0, fmt.Errorf("sketch: 수집 실행 지우기: %w", err)
	}
	// 문서 기록은 그 안의 span이 모두 TooOld가 된 뒤에 지운다.
	if _, err := tx.ExecContext(ctx, "DELETE FROM ingested_document WHERE ingested_at < ?", cutoff.Add(-s.cfg.FutureSkew).Unix()); err != nil {
		return 0, fmt.Errorf("sketch: 문서 기록 지우기: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("sketch: 정리 커밋: %w", err)
	}
	return deleted, nil
}

// decodeSketch는 저장한 바이트를 읽고 매핑과 건수를 대조한다.
// 잘린 바이트는 디코더가 오류 없이 읽는 경우가 있어 건수 대조가 필요하다.
func (s *Store) decodeSketch(b []byte, requests int64, windowStart int64) (*ddsketch.DDSketch, error) {
	d, err := ddsketch.DecodeDDSketch(b, store.DenseStoreConstructor, nil)
	if err != nil || !s.mapping.Equals(d.IndexMapping) || d.GetCount() != float64(requests) {
		return nil, fmt.Errorf("%w: 창 %s", ErrCorruptSketch, time.Unix(windowStart, 0).UTC().Format(time.RFC3339))
	}
	return d, nil
}

func (s *Store) newSketch() *ddsketch.DDSketch {
	return ddsketch.NewDDSketch(s.mapping, store.NewDenseStore(), store.NewDenseStore())
}
