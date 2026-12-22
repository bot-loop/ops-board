package sketch

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"
	"github.com/DataDog/sketches-go/ddsketch/mapping"
	"github.com/DataDog/sketches-go/ddsketch/store"
	_ "modernc.org/sqlite" // database/sql 드라이버 등록
)

//go:embed schema.sql
var schemaSQL string

const schemaVersion = 1

// Store는 SQLite 파일 하나다. 여러 고루틴에서 써도 된다.
type Store struct {
	db      *sql.DB
	cfg     Config
	mapping mapping.IndexMapping
}

// Open은 파일이 없으면 만들고, 있으면 스키마 버전과 상대 오차를 대조한다.
func Open(ctx context.Context, path string, cfg Config) (*Store, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	m, err := mapping.NewLogarithmicMapping(cfg.RelativeAccuracy)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadConfig, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("sketch: 경로 해석: %w", err)
	}
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	switch {
	case err == nil:
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("sketch: 파일 만들기: %w", err)
		}
	case !errors.Is(err, fs.ErrExist):
		return nil, fmt.Errorf("sketch: 파일 만들기: %w", err)
	}

	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Set("_txlock", "immediate")
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("sketch: 저장소 열기: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, cfg: cfg, mapping: m}
	if err := s.init(ctx); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

// init은 스키마를 만들거나 대조한 뒤에 WAL로 바꾼다. 거부할 파일은 고치지 않는다.
func (s *Store) init(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sketch: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var version, tables int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("sketch: 스키마 버전 읽기: %w", err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&tables); err != nil {
		return fmt.Errorf("sketch: 표 목록 읽기: %w", err)
	}
	switch {
	case version == 0 && tables == 0:
		if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
			return fmt.Errorf("sketch: 표 만들기: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO meta (id, relative_accuracy) VALUES (1, ?)", s.cfg.RelativeAccuracy); err != nil {
			return fmt.Errorf("sketch: meta 저장: %w", err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
			return fmt.Errorf("sketch: 스키마 버전 기록: %w", err)
		}
	case version != schemaVersion:
		return fmt.Errorf("%w: user_version %d", ErrSchemaVersion, version)
	default:
		var accuracy float64
		if err := tx.QueryRowContext(ctx, "SELECT relative_accuracy FROM meta WHERE id = 1").Scan(&accuracy); err != nil {
			return fmt.Errorf("sketch: meta 읽기: %w", err)
		}
		if accuracy != s.cfg.RelativeAccuracy {
			return fmt.Errorf("%w: 저장 %v, 설정 %v", ErrAccuracyMismatch, accuracy, s.cfg.RelativeAccuracy)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sketch: 스키마 커밋: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		return fmt.Errorf("sketch: WAL 설정: %w", err)
	}
	return nil
}

// Close는 저장소를 닫는다.
func (s *Store) Close() error { return s.db.Close() }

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
