package alert

// 차단 제안 기록이다. 계약은 docs/design/v0.3.md의 #15 절에 있다.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// BlockProposal은 낸 차단 제안 하나다.
type BlockProposal struct {
	Gateway, CIDR string
	Seq           int
	ID            string // 제안 문서의 ID
	Fingerprint   string
	Number        int
	TTL           time.Duration
	At            time.Time
}

// BlockProposalCount는 게이트웨이와 대역에 낸 제안 수다.
func (s *Store) BlockProposalCount(ctx context.Context, gateway, cidr string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM block_proposal WHERE gateway = ? AND cidr = ?",
		gateway, cidr).Scan(&n); err != nil {
		return 0, fmt.Errorf("alert: 차단 제안 읽기: %w", err)
	}
	return n, nil
}

// BlockProposals는 [from, to)에 낸 제안을 시각, ID 순서로 돌려준다.
func (s *Store) BlockProposals(ctx context.Context, from, to time.Time) ([]BlockProposal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT gateway, cidr, seq, proposal_id, fingerprint, number, ttl, proposed_at
		FROM block_proposal WHERE proposed_at >= ? AND proposed_at < ? ORDER BY proposed_at, proposal_id`,
		from.Unix(), to.Unix())
	if err != nil {
		return nil, fmt.Errorf("alert: 차단 제안 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []BlockProposal
	for rows.Next() {
		var p BlockProposal
		var ttl, at int64
		if err := rows.Scan(&p.Gateway, &p.CIDR, &p.Seq, &p.ID, &p.Fingerprint, &p.Number, &ttl, &at); err != nil {
			return nil, fmt.Errorf("alert: 차단 제안 읽기: %w", err)
		}
		p.TTL, p.At = time.Duration(ttl)*time.Second, time.Unix(at, 0).UTC()
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alert: 차단 제안 읽기: %w", err)
	}
	return out, nil
}

// MarkBlockProposed는 낸 제안을 남긴다. 같은 ID가 있으면 그대로 두고, 다른 ID가 같은 Seq면 오류다.
// 만료가 없거나 하루를 넘는 제안은 표가 거부한다.
func (s *Store) MarkBlockProposed(ctx context.Context, p BlockProposal) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("alert: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var found int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM block_proposal WHERE proposal_id = ?", p.ID).Scan(&found)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("alert: 차단 제안 읽기: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO block_proposal
		(gateway, cidr, seq, proposal_id, fingerprint, number, ttl, proposed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.Gateway, p.CIDR, p.Seq, p.ID, p.Fingerprint, p.Number, int64(p.TTL/time.Second), p.At.Unix()); err != nil {
		return fmt.Errorf("alert: 차단 제안 기록: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("alert: 커밋: %w", err)
	}
	return nil
}
