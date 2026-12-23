package candidate

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/bot-loop/ops-board/rules"
)

// 판정이 남기는 이력의 원인이다.
const (
	causeSatisfied    = "rule_satisfied"
	causeNotSatisfied = "rule_not_satisfied"
	causeReturned     = "returned"
	causeReevaluated  = "reevaluated"
	causeExpired      = "suppression_expired"
	causeKnownIssue   = "known_issue"
	causeIssueClosed  = "issue_closed"
	// 같은 날짜를 다시 판정해 그 날짜의 되돌아옴을 취소하거나 되살린 이력이다.
	causeReturnReverted = "return_reverted"
	causeReturnRestored = "return_restored"
)

// lastReturnEvents는 (후보, 날짜)마다 마지막 되돌아옴 관련 이력의 id를 고른다.
// 마지막이 return_reverted면 그 날짜의 되돌아옴은 세지 않는다. 뒤에 붙는 ?는 returnCauses다.
const lastReturnEvents = `SELECT max(id) FROM candidate_event WHERE cause IN (?, ?, ?, ?)`

var returnCauses = []any{causeReturned, causeIssueClosed, causeReturnReverted, causeReturnRestored}

// Evaluation은 저장소에 반영할 판정 하나다. Report.Collected가 false인 판정은 넘기지 않는다.
type Evaluation struct {
	RuleID, RuleVersion string
	Report              rules.Report
	Known               *rules.Known // nil이면 확인하지 않음
}

// Apply는 판정 하나를 트랜잭션 하나로 반영하고 이 판정에 나온 후보의 상태를 돌려준다.
// 판정에 없는 후보는 undecided로 본다. 앞선 판정보다 이른 날짜는 ErrStaleDate다.
func (s *Store) Apply(ctx context.Context, e Evaluation, now time.Time) ([]Record, error) {
	var out []Record
	date := e.Report.Date
	err := s.update(ctx, func(tx *sql.Tx) error {
		last, err := lastDate(ctx, tx, e.RuleID)
		if err != nil {
			return err
		}
		if date < last {
			return fmt.Errorf("%w: %s, 마지막 판정 %s", ErrStaleDate, date, last)
		}
		found, err := query(ctx, tx, "WHERE rule_id = ?", e.RuleID)
		if err != nil {
			return err
		}
		stored := map[string]Record{}
		for _, r := range found {
			stored[r.Fingerprint] = r
		}

		for _, v := range e.Report.Endpoints {
			fp := Fingerprint(e.RuleID, v.Key)
			r, ok := stored[fp]
			if !ok {
				if v.Verdict != rules.Satisfied {
					continue
				}
				r = Record{Fingerprint: fp, Key: v.Key, RuleID: e.RuleID, FirstSeenOn: date}
			}
			delete(stored, fp)
			if v.Verdict == rules.Satisfied {
				r.LevelMS, r.SlowDays, r.LastSeenOn = v.LevelMS, v.SlowDays, date
			}
			var prior sameDate
			if ok {
				if prior, err = readSameDate(ctx, tx, r, date); err != nil {
					return err
				}
			}
			events := step(&r, v.Verdict, date, prior, e.Known, now)
			write := save
			if !ok {
				write = insert
			}
			if err := write(ctx, tx, r); err != nil {
				return err
			}
			if err := log(ctx, tx, now, events...); err != nil {
				return err
			}
			out = append(out, r)
		}
		// 남은 것은 기간 안에 자료가 없는 후보다. 거절 만료와 known만 반영된다.
		for _, r := range stored {
			events := step(&r, rules.Undecided, date, sameDate{}, e.Known, now)
			if err := save(ctx, tx, r); err != nil {
				return err
			}
			if err := log(ctx, tx, now, events...); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO evaluation (rule_id, date, rule_version, evaluated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (rule_id) DO UPDATE SET date = excluded.date, rule_version = excluded.rule_version,
			evaluated_at = excluded.evaluated_at`, e.RuleID, date, e.RuleVersion, now.Unix()); err != nil {
			return fmt.Errorf("candidate: 판정 기록: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// step은 후보 하나에 판정 하나를 반영하고 상태를 바꾼 만큼의 이력을 돌려준다.
// 상태가 빈 값이면 규칙을 처음 만족한 후보다.
// prior는 이 날짜를 앞서 판정하며 남긴 것이다. Undecided에는 쓰지 않는다.
func step(r *Record, verdict rules.Verdict, date string, prior sameDate, known *rules.Known, now time.Time) []event {
	var events []event
	note := func(to State, cause, detail string) {
		events = append(events, event{record: r.Fingerprint, date: date, from: r.State, to: to, cause: cause, detail: detail})
	}
	move := func(to State, cause, detail string) {
		note(to, cause, detail)
		r.State, r.ChangedAt = to, now
	}
	comeBack := func(cause, detail string) {
		r.ReturnCount++
		r.ReturnedOn = date
		move(StateOpen, cause, detail)
	}

	if r.State == StateSuppressed && r.SuppressedUntil < date {
		r.SuppressedBy, r.SuppressReason, r.SuppressedUntil = "", "", ""
		move(StateOpen, causeExpired, "")
	}
	switch {
	case r.State == "":
		move(StateOpen, causeSatisfied, "")
	case verdict == rules.NotSatisfied && (r.State == StateOpen || r.State == StateIssued):
		// 최종 판정이 not_satisfied면 이 날짜의 되돌아옴은 없던 것이다.
		// droppedFrom이 마지막 이력을 읽으므로 취소 이력은 닫는 이력보다 먼저 남긴다.
		if r.ReturnedOn == date {
			r.ReturnCount -= prior.returns
			r.ReturnedOn = prior.returnedOn
			note(r.State, causeReturnReverted, "")
		}
		r.ResolvedOn = date
		move(StateResolved, causeNotSatisfied, "")
	// 같은 날짜를 다시 판정해 뒤집힌 것은 되돌아옴으로 세지 않고 뒤집기 전 상태로 복구한다.
	case verdict == rules.Satisfied && prior.dropped != "":
		r.ResolvedOn = ""
		move(prior.dropped, causeReevaluated, "")
	// 사람이 닫은 후보는 닫을 때까지 판정한 날짜(resolved_on)를 다시 실행해도 그대로다.
	case verdict == rules.Satisfied && r.State == StateResolved && date > r.ResolvedOn:
		r.ResolvedOn = ""
		comeBack(causeReturned, "")
	}
	// 취소한 날짜를 다시 만족으로 판정하면 되살린다. 사람이 닫은 후보는 그대로 둔다.
	if verdict == rules.Satisfied && prior.reverted && r.State != StateResolved {
		r.ReturnCount += prior.returns
		r.ReturnedOn = date
		note(r.State, causeReturnRestored, "")
	}

	if known == nil {
		return events
	}
	ref, listed := known.Refs[rules.EndpointID(r.Key)]
	switch {
	case r.State == StateOpen && listed:
		r.IssueRef = ref
		move(StateIssued, causeKnownIssue, ref)
	// 상태를 바꾼 뒤에 만든 목록에 없으면 이슈가 닫힌 것이다.
	case r.State == StateIssued && verdict == rules.Satisfied && !listed && known.AsOf.Unix() > r.ChangedAt.Unix():
		comeBack(causeIssueClosed, r.IssueRef)
	}
	return events
}

// sameDate는 후보 하나를 같은 날짜로 앞서 판정하며 남긴 것이다.
type sameDate struct {
	dropped    State  // 이 날짜의 판정이 닫기 전 상태. 규칙이 닫은 후보가 아니면 빈 값
	returns    int    // 이 날짜에 되돌아온 횟수. 취소한 것도 포함
	reverted   bool   // 그 되돌아옴을 취소한 상태
	returnedOn string // 이 날짜보다 앞서 마지막으로 되돌아온 날짜. 취소한 날짜는 뺌
}

func readSameDate(ctx context.Context, tx *sql.Tx, r Record, date string) (sameDate, error) {
	var d sameDate
	if r.State == StateResolved && r.ResolvedOn == date {
		var err error
		if d.dropped, err = droppedFrom(ctx, tx, r.Fingerprint); err != nil {
			return sameDate{}, err
		}
	}
	args := []any{r.Fingerprint, date, causeReturned, causeIssueClosed}
	args = append(append(args, returnCauses...), r.Fingerprint, date)
	args = append(append(args, returnCauses...), r.Fingerprint, date, causeReturnReverted)
	var last string
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM candidate_event WHERE fingerprint = ? AND date = ? AND cause IN (?, ?)),
		COALESCE((SELECT cause FROM candidate_event WHERE id =
			(`+lastReturnEvents+` AND fingerprint = ? AND date = ?)), ''),
		COALESCE((SELECT max(date) FROM candidate_event WHERE id IN
			(`+lastReturnEvents+` AND fingerprint = ? AND date < ? GROUP BY date) AND cause <> ?), '')`,
		args...).Scan(&d.returns, &last, &d.returnedOn); err != nil {
		return sameDate{}, fmt.Errorf("candidate: 같은 날짜 이력 읽기: %w", err)
	}
	d.reverted = last == causeReturnReverted
	return d, nil
}

// droppedFrom은 닫힌 후보의 마지막 이력이 규칙 판정이면 닫기 전 상태를, 사람의 결정이면 빈 값을 돌려준다.
func droppedFrom(ctx context.Context, tx *sql.Tx, fp string) (State, error) {
	var from State
	var cause string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(from_state, ''), cause FROM candidate_event
		WHERE fingerprint = ? ORDER BY id DESC LIMIT 1`, fp).Scan(&from, &cause); err != nil {
		return "", fmt.Errorf("candidate: 마지막 이력 읽기: %w", err)
	}
	if cause != causeNotSatisfied {
		return "", nil
	}
	return from, nil
}
