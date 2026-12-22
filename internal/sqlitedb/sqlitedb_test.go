package sqlitedb

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const (
	step1 = "CREATE TABLE a (v)"
	step2 = "CREATE TABLE b (v)"
)

func open(t *testing.T, path string, steps []string, check func(context.Context, *sql.Tx, bool) error) (*sql.DB, error) {
	t.Helper()
	db, err := Open(t.Context(), path, steps, check)
	if err == nil {
		t.Cleanup(func() { _ = db.Close() })
	}
	return db, err
}

func number(t *testing.T, db *sql.DB, q string) (n int) {
	t.Helper()
	if err := db.QueryRowContext(t.Context(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenCreatesAndUpgrades(t *testing.T) {
	// ?와 %는 DSN에서 이스케이프해야 하는 문자
	path := filepath.Join(t.TempDir(), "s?%.db")
	var created []bool
	check := func(_ context.Context, _ *sql.Tx, c bool) error {
		created = append(created, c)
		return nil
	}
	db, err := open(t, path, []string{step1}, check)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	var mode string
	if err := db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatal(mode, err)
	}
	if _, err := db.ExecContext(t.Context(), "INSERT INTO a VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	// 이미 실행한 단계는 다시 실행하지 않는다. 다시 실행하면 CREATE TABLE a가 실패한다.
	db, err = open(t, path, []string{step1, step2}, check)
	if err != nil {
		t.Fatal(err)
	}
	if number(t, db, "PRAGMA user_version") != 2 || number(t, db, "SELECT count(*) FROM a") != 1 || number(t, db, "SELECT count(*) FROM b") != 0 {
		t.Error("올린 스키마가 다름")
	}
	if _, err := open(t, path, []string{step1, step2}, nil); err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 || !created[0] || created[1] {
		t.Errorf("created = %v", created)
	}
}

func TestOpenRollsBackOnCheckError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	boom := errors.New("boom")
	_, err := open(t, path, []string{step1}, func(context.Context, *sql.Tx, bool) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	db, err := open(t, path, []string{step1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if number(t, db, "SELECT count(*) FROM a") != 0 {
		t.Error("표가 없음")
	}
}

func TestOpenLeavesForeignFileUnchanged(t *testing.T) {
	for name, setup := range map[string]string{
		"unversioned_tables": "CREATE TABLE other (a)",
		"newer_version":      "PRAGMA user_version = 2",
		"negative_version":   "PRAGMA user_version = -1",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "other.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), setup); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := open(t, path, []string{step1}, nil); !errors.Is(err, ErrSchema) {
				t.Fatalf("err = %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("거부한 파일이 바뀜", err)
			}
		})
	}
}

// written은 step1을 적용한 파일이다.
func written(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s?%.db")
	db, err := Open(t.Context(), path, []string{step1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func openReadOnly(t *testing.T, path string, version int) (*sql.DB, error) {
	t.Helper()
	db, err := OpenReadOnly(t.Context(), path, version)
	if err == nil {
		t.Cleanup(func() { _ = db.Close() })
	}
	return db, err
}

func TestOpenReadOnlyRejectsWrite(t *testing.T) {
	db, err := openReadOnly(t, written(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	if n := number(t, db, "SELECT count(*) FROM a"); n != 0 {
		t.Fatal(n)
	}
	for _, q := range []string{"INSERT INTO a VALUES (1)", "CREATE TEMP TABLE x (v)"} {
		if _, err := db.ExecContext(t.Context(), q); err == nil {
			t.Errorf("%s: 성공", q)
		}
	}
	// query_only를 꺼도 mode=ro가 막는다.
	if _, err := db.ExecContext(t.Context(), "PRAGMA query_only = 0"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "INSERT INTO a VALUES (1)"); err == nil {
		t.Error("query_only를 끈 뒤 쓰기 성공")
	}
}

func TestOpenReadOnlyDoesNotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "none.db")
	if _, err := openReadOnly(t, path, 0); err == nil {
		t.Error("없는 파일을 엶")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("파일이 생김: %v", err)
	}
}

func TestOpenReadOnlyDoesNotUpgrade(t *testing.T) {
	path := written(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openReadOnly(t, path, 2); !errors.Is(err, ErrSchema) {
		t.Errorf("err = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("파일이 바뀜: %v", err)
	}
}

func TestOpenReadOnlySeesWriter(t *testing.T) {
	path := written(t)
	w, err := open(t, path, []string{step1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := openReadOnly(t, path, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ExecContext(t.Context(), "INSERT INTO a VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if n := number(t, r, "SELECT count(*) FROM a"); n != 1 {
		t.Errorf("새 행 %d개", n)
	}
}
