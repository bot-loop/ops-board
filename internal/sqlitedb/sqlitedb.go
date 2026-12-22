// Package sqlitedb는 SQLite 파일을 열고 user_version으로 스키마를 맞춘다.
package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // database/sql 드라이버 등록
)

// ErrSchema는 이 코드가 만든 것으로 볼 수 없는 파일이다.
var ErrSchema = errors.New("sqlitedb: 알 수 없는 저장소 스키마")

// Open은 파일이 없으면 0600으로 만든다. steps[user_version:]를 한 트랜잭션에서 실행하고
// user_version을 len(steps)로 맞춘 뒤 WAL로 바꾼다. 거부한 파일은 고치지 않는다.
// check는 스키마를 맞춘 뒤 커밋 전에 부른다. created는 이번에 새로 만든 DB인지다. nil이면 건너뛴다.
func Open(ctx context.Context, path string, steps []string, check func(ctx context.Context, tx *sql.Tx, created bool) error) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: 경로 해석: %w", err)
	}
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	switch {
	case err == nil:
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("sqlitedb: 파일 만들기: %w", err)
		}
	case !errors.Is(err, fs.ErrExist):
		return nil, fmt.Errorf("sqlitedb: 파일 만들기: %w", err)
	}

	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Set("_txlock", "immediate")
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: 저장소 열기: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, steps, check); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

// OpenReadOnly는 있는 파일을 읽기 전용으로 연다. 파일을 만들지 않고 스키마를 올리지 않는다.
// user_version이 version과 다르면 ErrSchema다.
func OpenReadOnly(ctx context.Context, path string, version int) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: 경로 해석: %w", err)
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: 저장소 열기: %w", err)
	}
	db.SetMaxOpenConns(1)
	var got int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&got); err != nil {
		return nil, errors.Join(fmt.Errorf("sqlitedb: %s 읽기: %w", abs, err), db.Close())
	}
	if got != version {
		return nil, errors.Join(fmt.Errorf("%w: user_version %d, 필요 %d. 쓰는 명령을 한 번 실행해야 함", ErrSchema, got, version), db.Close())
	}
	return db, nil
}

// migrate는 스키마를 만들거나 대조한 뒤에 WAL로 바꾼다.
func migrate(ctx context.Context, db *sql.DB, steps []string, check func(context.Context, *sql.Tx, bool) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlitedb: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var version, objects int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("sqlitedb: 스키마 버전 읽기: %w", err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil {
		return fmt.Errorf("sqlitedb: 표 목록 읽기: %w", err)
	}
	if version < 0 || version > len(steps) || (version == 0 && objects > 0) {
		return fmt.Errorf("%w: user_version %d", ErrSchema, version)
	}
	for i := version; i < len(steps); i++ {
		if _, err := tx.ExecContext(ctx, steps[i]); err != nil {
			return fmt.Errorf("sqlitedb: 스키마 %d단계: %w", i+1, err)
		}
	}
	if version < len(steps) {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(steps))); err != nil {
			return fmt.Errorf("sqlitedb: 스키마 버전 기록: %w", err)
		}
	}
	if check != nil {
		if err := check(ctx, tx, version == 0); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlitedb: 스키마 커밋: %w", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		return fmt.Errorf("sqlitedb: WAL 설정: %w", err)
	}
	return nil
}
