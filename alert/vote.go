package alert

// 투표, 음소거 기록, 제안 기록이다. 계약은 docs/design/v0.2.md의 #9 절에 있다.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// 투표의 값이다.
const (
	VoteNeeded    = "needed"     // 봐야 했음
	VoteNotNeeded = "not_needed" // 안 봐도 됐음
)

// ErrNoOccurrence는 없는 지문이나 발생 번호다.
var ErrNoOccurrence = errors.New("alert: 없는 발생")

// Vote는 한 사람이 발생 하나에 낸 표다.
type Vote struct {
	Fingerprint string
	Number      int
	Person      string
	Value       string
}

// Vote는 표를 남기고 그 발생을 돌려준다. 같은 사람의 다시 낸 표는 마지막 값이 되고 앞의 값은 vote_event에 남는다.
func (s *Store) Vote(ctx context.Context, v Vote, now time.Time) (Occurrence, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Occurrence{}, fmt.Errorf("alert: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// 외래 키를 켜지 않으므로 발생이 있는지 여기서 확인한다.
	o, err := occurrence(ctx, tx, v.Fingerprint, v.Number)
	if err != nil {
		return Occurrence{}, err
	}
	for _, q := range []string{
		`INSERT INTO vote (fingerprint, number, person, value, voted_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT DO UPDATE SET value = excluded.value, voted_at = excluded.voted_at`,
		`INSERT INTO vote_event (fingerprint, number, person, value, voted_at) VALUES (?, ?, ?, ?, ?)`,
	} {
		if _, err := tx.ExecContext(ctx, q, v.Fingerprint, v.Number, v.Person, v.Value, now.Unix()); err != nil {
			return Occurrence{}, fmt.Errorf("alert: 표 기록: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Occurrence{}, fmt.Errorf("alert: 커밋: %w", err)
	}
	return o, nil
}

func occurrence(ctx context.Context, tx *sql.Tx, fingerprint string, number int) (Occurrence, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+occurrenceColumns+` FROM occurrence o
		WHERE o.fingerprint = ? AND o.number = ?`, fingerprint, number)
	if err != nil {
		return Occurrence{}, fmt.Errorf("alert: 발생 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Occurrence{}, fmt.Errorf("alert: 발생 읽기: %w", err)
		}
		return Occurrence{}, fmt.Errorf("%w: %s #%d", ErrNoOccurrence, fingerprint, number)
	}
	o, err := scanOccurrence(rows)
	if err != nil {
		return Occurrence{}, fmt.Errorf("alert: 발생 읽기: %w", err)
	}
	return o, rows.Close()
}

// Votes는 지금 남아 있는 표 전부다. 지문, 발생 번호, 사람 순서다.
func (s *Store) Votes(ctx context.Context) ([]Vote, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT fingerprint, number, person, value FROM vote ORDER BY fingerprint, number, person")
	if err != nil {
		return nil, fmt.Errorf("alert: 표 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Vote
	for rows.Next() {
		var v Vote
		if err := rows.Scan(&v.Fingerprint, &v.Number, &v.Person, &v.Value); err != nil {
			return nil, fmt.Errorf("alert: 표 읽기: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alert: 표 읽기: %w", err)
	}
	return out, nil
}

// RecordMuted는 음소거로 내보내지 않은 알림을 남긴다. 만료 뒤에도 열려 있으면 Due에 mute_expired로 나온다.
func (s *Store) RecordMuted(ctx context.Context, n Notice, silenceID string, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO muted (fingerprint, number, severity, silence_id, muted_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET silence_id = excluded.silence_id, muted_at = excluded.muted_at`,
		n.Fingerprint, n.Number, n.Severity, silenceID, now.Unix()); err != nil {
		return fmt.Errorf("alert: 음소거 기록: %w", err)
	}
	return nil
}

// LastProposed는 지문마다 마지막으로 음소거를 제안한 UTC 날짜다.
func (s *Store) LastProposed(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT fingerprint, max(proposed_on) FROM mute_proposal GROUP BY fingerprint")
	if err != nil {
		return nil, fmt.Errorf("alert: 제안 기록 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var fingerprint, day string
		if err := rows.Scan(&fingerprint, &day); err != nil {
			return nil, fmt.Errorf("alert: 제안 기록 읽기: %w", err)
		}
		out[fingerprint] = day
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alert: 제안 기록 읽기: %w", err)
	}
	return out, nil
}

// MarkProposed는 낸 제안을 남긴다. 같은 날의 같은 지문은 그대로 둔다.
func (s *Store) MarkProposed(ctx context.Context, fingerprint, day, proposalID string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO mute_proposal (fingerprint, proposed_on, proposal_id)
		VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, fingerprint, day, proposalID); err != nil {
		return fmt.Errorf("alert: 제안 기록: %w", err)
	}
	return nil
}
