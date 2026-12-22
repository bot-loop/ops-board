package candidate

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

// LogError는 한 주 로그에서 고른 오류 묶음 하나다.
type LogError struct {
	Fingerprint, Service, Scope, Template string
	Method, Route, CodeRepo, CodeRef      string
	Count, Days                           int
}

// LogResult는 반영한 결과다. Known은 이미 있어 새로 만들지 않은 후보다.
type LogResult struct {
	New, Returned, Known []Record
	OverLimit            int
}

// ApplyLogErrors는 monday가 첫날인 주의 오류를 트랜잭션 하나로 반영한다.
// 새로 만들거나 되돌아오는 후보는 그 주에 limit개까지다. 앞선 판정보다 이른 주는 ErrStaleDate다.
func (s *Store) ApplyLogErrors(ctx context.Context, ruleID, ruleVersion, monday string, limit int, found []LogError,
	now time.Time) (LogResult, error) {
	found = slices.Clone(found)
	slices.SortFunc(found, func(a, b LogError) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(b.Days, a.Days), cmp.Compare(a.Fingerprint, b.Fingerprint))
	})
	var out LogResult
	err := s.update(ctx, func(tx *sql.Tx) error {
		last, err := lastDate(ctx, tx, ruleID)
		if err != nil {
			return err
		}
		if monday < last {
			return fmt.Errorf("%w: %s, 마지막 판정 %s", ErrStaleDate, monday, last)
		}
		all, err := query(ctx, tx, "WHERE kind = ?", KindLogError)
		if err != nil {
			return err
		}
		stored := map[string]Record{}
		used := 0 // 이번 주의 몫을 이미 쓴 수
		for _, r := range all {
			stored[r.Fingerprint] = r
			if r.FirstSeenOn == monday || r.ReturnedOn == monday {
				used++
			}
		}
		for _, f := range found {
			r, ok := stored[f.Fingerprint]
			expired := ok && r.State == StateSuppressed && r.SuppressedUntil < monday
			// 이번 주에 이미 본 뒤 사람이 닫은 후보는 같은 주를 다시 실행해도 되돌아온 것이 아니다.
			back := expired || ok && r.State == StateResolved && r.LastSeenOn < monday
			switch {
			case ok && !back:
				r.LastSeenOn = monday
				if err := save(ctx, tx, r); err != nil {
					return err
				}
				out.Known = append(out.Known, r)
				continue
			case used >= limit:
				out.OverLimit++
				continue
			}
			used++
			ev := event{record: f.Fingerprint, date: monday, from: r.State, to: StateOpen, cause: causeSatisfied}
			if !ok {
				r = Record{Fingerprint: f.Fingerprint, Kind: KindLogError, RuleID: ruleID, Scope: f.Scope, Template: f.Template,
					Key: sketch.Key{Service: f.Service}, FirstSeenOn: monday}
			} else {
				ev.cause = causeReturned
				if expired {
					ev.cause = causeExpired
				}
				r.ReturnCount++
				r.ReturnedOn = monday
				r.ResolvedOn, r.SuppressedBy, r.SuppressReason, r.SuppressedUntil = "", "", "", ""
			}
			r.State, r.ChangedAt, r.LastSeenOn = StateOpen, now, monday
			r.Method, r.Route, r.CodeRepo, r.CodeRef = f.Method, f.Route, f.CodeRepo, f.CodeRef
			r.LogCount, r.LogDays = f.Count, f.Days
			write := save
			if !ok {
				write = insert
			}
			if err := write(ctx, tx, r); err != nil {
				return err
			}
			if err := log(ctx, tx, now, ev); err != nil {
				return err
			}
			if ok {
				out.Returned = append(out.Returned, r)
			} else {
				out.New = append(out.New, r)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO evaluation (rule_id, date, rule_version, evaluated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (rule_id) DO UPDATE SET date = excluded.date, rule_version = excluded.rule_version,
			evaluated_at = excluded.evaluated_at`, ruleID, monday, ruleVersion, now.Unix()); err != nil {
			return fmt.Errorf("candidate: 판정 기록: %w", err)
		}
		return nil
	})
	if err != nil {
		return LogResult{}, err
	}
	return out, nil
}
