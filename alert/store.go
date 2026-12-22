package alert

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/internal/sqlitedb"
)

//go:embed schema.sql
var schemaSQL string

//go:embed schema_v2.sql
var schemaV2SQL string

//go:embed schema_v3.sql
var schemaV3SQL string

// Store는 알림 SQLite 파일 하나다.
type Store struct{ db *sql.DB }

// steps의 위치 i는 user_version i를 i+1로 올린다.
var steps = []string{schemaSQL, schemaV2SQL, schemaV3SQL}

// Open은 파일이 없으면 만든다.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sqlitedb.Open(ctx, path, steps, nil)
	return opened(db, err)
}

// OpenReadOnly는 있는 파일을 읽기 전용으로 연다. 스키마 버전이 다르면 ErrSchema다.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	db, err := sqlitedb.OpenReadOnly(ctx, path, len(steps))
	return opened(db, err)
}

func opened(db *sql.DB, err error) (*Store, error) {
	switch {
	case errors.Is(err, sqlitedb.ErrSchema):
		return nil, fmt.Errorf("%w: %w", ErrSchema, err)
	case err != nil:
		return nil, fmt.Errorf("alert: 저장소 열기: %w", err)
	}
	return &Store{db: db}, nil
}

// Close는 저장소를 닫는다.
func (s *Store) Close() error { return s.db.Close() }

// Observe는 판정 결과를 한 트랜잭션에서 반영한다. 신호가 없는 대상은 그대로 둔다.
func (s *Store) Observe(ctx context.Context, signals []Signal, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("alert: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, sig := range signals {
		if err := observe(ctx, tx, sig, now.Unix()); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("alert: 커밋: %w", err)
	}
	return nil
}

func observe(ctx context.Context, tx *sql.Tx, sig Signal, now int64) error {
	fp := Fingerprint(sig.RuleID, sig.Subject)
	var err error
	switch sig.State {
	case Unknown:
		return nil
	case OK:
		_, err = tx.ExecContext(ctx, "UPDATE occurrence SET resolved_at = ? WHERE fingerprint = ? AND resolved_at IS NULL", now, fp)
	case Firing:
		if sig.Severity != Ticket && sig.Severity != Page {
			return fmt.Errorf("%w: severity %q", ErrBadSignal, sig.Severity)
		}
		var res sql.Result
		// SET의 오른쪽은 바꾸기 전의 값을 읽는다.
		res, err = tx.ExecContext(ctx, `UPDATE occurrence SET
				escalated_at = CASE WHEN severity = 'ticket' AND ? = 'page' THEN ? ELSE escalated_at END,
				severity = ?, code = ?, rule_version = ?, service = nullif(?, '')
			WHERE fingerprint = ? AND resolved_at IS NULL`,
			sig.Severity, now, sig.Severity, sig.Code, sig.RuleVersion, sig.Service, fp)
		if err != nil {
			break
		}
		var open int64
		if open, err = res.RowsAffected(); err != nil || open > 0 {
			break
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO occurrence
				(fingerprint, number, rule_id, rule_version, subject, service, severity, code, fired_at)
			SELECT ?, coalesce(max(number), 0) + 1, ?, ?, ?, nullif(?, ''), ?, ?, ? FROM occurrence WHERE fingerprint = ?`,
			fp, sig.RuleID, sig.RuleVersion, sig.Subject, sig.Service, sig.Severity, sig.Code, now, fp)
	default:
		return fmt.Errorf("%w: state %q", ErrBadSignal, sig.State)
	}
	if err != nil {
		return fmt.Errorf("alert: 신호 반영: %w", err)
	}
	return nil
}

const occurrenceColumns = `o.fingerprint, o.number, o.rule_id, o.subject, coalesce(o.service, ''), o.severity, o.code,
	o.fired_at, o.escalated_at, o.resolved_at`

// scanOccurrence는 occurrenceColumns와 그 뒤의 extra 열을 읽는다.
func scanOccurrence(rows *sql.Rows, extra ...any) (Occurrence, error) {
	var o Occurrence
	var fired int64
	var escalated, resolved sql.NullInt64
	dest := append([]any{&o.Fingerprint, &o.Number, &o.RuleID, &o.Subject, &o.Service, &o.Severity, &o.Code,
		&fired, &escalated, &resolved}, extra...)
	if err := rows.Scan(dest...); err != nil {
		return Occurrence{}, err
	}
	o.FiredAt = time.Unix(fired, 0).UTC()
	if escalated.Valid {
		o.EscalatedAt = time.Unix(escalated.Int64, 0).UTC()
	}
	if resolved.Valid {
		o.ResolvedAt = time.Unix(resolved.Int64, 0).UTC()
	}
	return o, nil
}

// noticeKind는 발생 o를 지금 내보낼 때의 종류다. 같은 심각도로 음소거한 적이 있으면 mute_expired다.
const noticeKind = `CASE
	WHEN EXISTS (SELECT 1 FROM muted m WHERE m.fingerprint = o.fingerprint AND m.number = o.number AND m.severity = o.severity)
		THEN '` + KindMuteExpired + `'
	WHEN EXISTS (SELECT 1 FROM notice n WHERE n.fingerprint = o.fingerprint AND n.number = o.number)
		THEN '` + KindEscalated + `'
	ELSE '` + KindFired + `' END`

// Due는 열린 발생 가운데 지금 심각도 이상으로 내보낸 기록이 없는 것이다.
func (s *Store) Due(ctx context.Context, ruleID string) ([]Notice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+occurrenceColumns+`, `+noticeKind+`
		FROM occurrence o
		WHERE o.rule_id = ? AND o.resolved_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM notice n WHERE n.fingerprint = o.fingerprint AND n.number = o.number
				AND (n.severity = o.severity OR n.severity = 'page'))
		ORDER BY o.fingerprint`, ruleID)
	if err != nil {
		return nil, fmt.Errorf("alert: 내보낼 알림 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Notice
	for rows.Next() {
		var kind string
		o, err := scanOccurrence(rows, &kind)
		if err != nil {
			return nil, fmt.Errorf("alert: 내보낼 알림 읽기: %w", err)
		}
		out = append(out, Notice{ID: noticeID(o), Occurrence: o, Kind: kind})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alert: 내보낼 알림 읽기: %w", err)
	}
	return out, nil
}

// MarkNotified는 ids를 내보낸 것으로 남긴다. 이미 남긴 id는 그대로 둔다. 없는 발생의 id가 있으면 아무것도 남기지 않는다.
func (s *Store) MarkNotified(ctx context.Context, ids []string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("alert: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if err := markNotified(ctx, tx, id, now.Unix()); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("alert: 커밋: %w", err)
	}
	return nil
}

func markNotified(ctx context.Context, tx *sql.Tx, id string, now int64) error {
	parts := strings.Split(id, "-")
	if len(parts) != 3 || (Severity(parts[2]) != Ticket && Severity(parts[2]) != Page) {
		return fmt.Errorf("%w: %q", ErrBadNotice, id)
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil {
		return fmt.Errorf("%w: %q", ErrBadNotice, id)
	}
	// 지금 심각도가 아니라 id의 심각도로 종류를 정한다.
	var kind string
	err = tx.QueryRowContext(ctx, `SELECT `+noticeKind+`
		FROM (SELECT fingerprint, number, ? AS severity FROM occurrence WHERE fingerprint = ? AND number = ?) o`,
		parts[2], parts[0], number).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %q", ErrBadNotice, id)
	}
	if err != nil {
		return fmt.Errorf("alert: 발생 읽기: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO notice (fingerprint, number, severity, kind, notified_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, parts[0], number, parts[2], kind, now); err != nil {
		return fmt.Errorf("alert: 알림 기록: %w", err)
	}
	return nil
}

// Occurrences는 [from, to)와 겹치는 발생을 시작 시각 순서로 돌려준다.
func (s *Store) Occurrences(ctx context.Context, from, to time.Time) ([]Occurrence, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+occurrenceColumns+` FROM occurrence o
		WHERE o.fired_at < ? AND (o.resolved_at IS NULL OR o.resolved_at >= ?)
		ORDER BY o.fired_at, o.fingerprint, o.number`, to.Unix(), from.Unix())
	if err != nil {
		return nil, fmt.Errorf("alert: 발생 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Occurrence
	for rows.Next() {
		o, err := scanOccurrence(rows)
		if err != nil {
			return nil, fmt.Errorf("alert: 발생 읽기: %w", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alert: 발생 읽기: %w", err)
	}
	return out, nil
}

// PeriodStats는 한 기간에 내보낸 알림의 수다. 투표자는 담지 않는다.
type PeriodStats struct {
	Page, Ticket    int // 내보낸 알림 수
	Notified, Voted int // 알림을 내보낸 발생과, 그 가운데 표가 하나 이상인 발생
}

// PeriodStats는 [from, to)에 내보낸 알림을 센다.
func (s *Store) PeriodStats(ctx context.Context, from, to time.Time) (PeriodStats, error) {
	var out PeriodStats
	err := s.db.QueryRowContext(ctx, `WITH sent AS (
			SELECT fingerprint, number, severity FROM notice WHERE notified_at >= ? AND notified_at < ?),
		occurred AS (SELECT DISTINCT fingerprint, number FROM sent)
		SELECT
			(SELECT count(*) FROM sent WHERE severity = 'page'),
			(SELECT count(*) FROM sent WHERE severity = 'ticket'),
			(SELECT count(*) FROM occurred),
			(SELECT count(*) FROM occurred o WHERE EXISTS (
				SELECT 1 FROM vote v WHERE v.fingerprint = o.fingerprint AND v.number = o.number))`,
		from.Unix(), to.Unix()).Scan(&out.Page, &out.Ticket, &out.Notified, &out.Voted)
	if err != nil {
		return PeriodStats{}, fmt.Errorf("alert: 기간의 알림 읽기: %w", err)
	}
	return out, nil
}
