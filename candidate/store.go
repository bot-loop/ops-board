package candidate

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bot-loop/ops-board/internal/sqlitedb"
	"github.com/bot-loop/ops-board/sketch"
)

//go:embed schema.sql
var schemaSQL string

//go:embed schema_v2.sql
var schemaV2SQL string

//go:embed schema_v3.sql
var schemaV3SQL string

// steps의 위치 i는 user_version i를 i+1로 올린다.
var steps = []string{schemaSQL, schemaV2SQL, schemaV3SQL}

const (
	maxNameBytes     = 200 // --by, --ref
	maxReasonBytes   = 500
	maxSuppressDays  = 180
	causeHuman       = "human"
	candidateColumns = `fingerprint, CASE kind WHEN 'slow_endpoint' THEN '' ELSE kind END, service, COALESCE(method, ''), COALESCE(route, ''), COALESCE(scope, ''),
		COALESCE(template, ''), rule_id, state, COALESCE(level_ms, 0), COALESCE(slow_days, 0),
		COALESCE(log_count, 0), COALESCE(log_days, 0), COALESCE(code_repo, ''), COALESCE(code_ref, ''),
		first_seen_on, last_seen_on, return_count, COALESCE(returned_on, ''), COALESCE(resolved_on, ''),
		COALESCE(suppressed_by, ''), COALESCE(suppress_reason, ''), COALESCE(suppressed_until, ''),
		COALESCE(issue_ref, ''), changed_at`
)

// State는 후보의 상태다.
type State string

const (
	StateOpen       State = "open"       // 사람이 아직 보지 않았거나 결정하지 않음
	StateSuppressed State = "suppressed" // 사람이 거절함
	StateIssued     State = "issued"     // 이슈나 이슈 제안이 있음
	StateResolved   State = "resolved"   // 규칙을 만족하지 않게 됨
)

// Kind는 후보의 종류다. 늘 느린 엔드포인트가 zero 값이라 Apply가 만드는 Record는 종류를 적지 않는다.
// 저장소와 JSON의 이름은 slow_endpoint, log_error다.
type Kind string

const (
	KindSlow     Kind = ""
	KindLogError Kind = "log_error"

	slowName = "slow_endpoint"
)

// MarshalText는 encoding.TextMarshaler를 만족한다.
func (k Kind) MarshalText() ([]byte, error) {
	if k == KindSlow {
		return []byte(slowName), nil
	}
	return []byte(k), nil
}

// Record는 저장한 후보 하나다. 로그 후보는 Key의 Method와 Route가 빌 수 있다.
type Record struct {
	Fingerprint string
	Kind        Kind
	sketch.Key
	RuleID                                        string
	State                                         State
	LevelMS                                       float64
	SlowDays                                      int
	Scope, Template                               string // 로그 후보에만
	LogCount, LogDays                             int    // 로그 후보에만
	CodeRepo, CodeRef                             string // 코드 위치를 찾은 로그 후보에만
	FirstSeenOn, LastSeenOn                       string
	ReturnCount                                   int
	ReturnedOn, ResolvedOn                        string // 없으면 빈 문자열
	SuppressedBy, SuppressReason, SuppressedUntil string
	IssueRef                                      string
	ChangedAt                                     time.Time
}

// event는 상태 변경 이력 한 줄이다. 빈 문자열은 NULL로 저장한다.
type event struct {
	date                         string
	from, to                     State
	cause, actor, detail, record string
}

// Store는 후보 상태의 SQLite 파일 하나다. 집계 저장소와 다른 파일을 쓴다.
type Store struct{ db *sql.DB }

// Open은 파일이 없으면 만든다. 후보 저장소가 아닌 파일은 고치지 않고 sqlitedb.ErrSchema를 돌려준다.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sqlitedb.Open(ctx, path, steps, checkTables)
	if err != nil {
		return nil, fmt.Errorf("candidate: 저장소 열기: %w", err)
	}
	return &Store{db: db}, nil
}

// OpenReadOnly는 있는 파일을 읽기 전용으로 연다. 후보 저장소가 아니거나 스키마 버전이 다르면 sqlitedb.ErrSchema다.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	db, err := sqlitedb.OpenReadOnly(ctx, path, len(steps))
	if err != nil {
		return nil, fmt.Errorf("candidate: 저장소 열기: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("candidate: 트랜잭션 시작: %w", err), db.Close())
	}
	err = checkTables(ctx, tx, false)
	if err = errors.Join(err, tx.Rollback()); err != nil {
		return nil, errors.Join(fmt.Errorf("candidate: 저장소 열기: %w", err), db.Close())
	}
	return &Store{db: db}, nil
}

// checkTables는 user_version이 같은 다른 저장소(sketch 등)를 거른다.
func checkTables(ctx context.Context, tx *sql.Tx, _ bool) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema
		WHERE type = 'table' AND name IN ('candidate', 'candidate_event', 'evaluation')`).Scan(&n); err != nil {
		return fmt.Errorf("표 확인: %w", err)
	}
	if n != 3 {
		return fmt.Errorf("%w: 후보 저장소의 표가 아님", sqlitedb.ErrSchema)
	}
	return nil
}

// Close는 저장소를 닫는다.
func (s *Store) Close() error { return s.db.Close() }

// update는 fn을 트랜잭션 하나에서 실행한다. fn이 실패하면 아무것도 남지 않는다.
func (s *Store) update(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("candidate: 트랜잭션 시작: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("candidate: 커밋: %w", err)
	}
	return nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// query는 where에 맞는 후보를 서비스, 메서드, 라우트, 규칙, 지문 순서로 읽는다.
func query(ctx context.Context, q querier, where string, args ...any) ([]Record, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+candidateColumns+" FROM candidate "+where+
		" ORDER BY service, method, route, rule_id, fingerprint", args...)
	if err != nil {
		return nil, fmt.Errorf("candidate: 후보 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Record
	for rows.Next() {
		var r Record
		var changed int64
		if err := rows.Scan(&r.Fingerprint, &r.Kind, &r.Service, &r.Method, &r.Route, &r.Scope, &r.Template, &r.RuleID,
			&r.State, &r.LevelMS, &r.SlowDays, &r.LogCount, &r.LogDays, &r.CodeRepo, &r.CodeRef,
			&r.FirstSeenOn, &r.LastSeenOn, &r.ReturnCount, &r.ReturnedOn, &r.ResolvedOn,
			&r.SuppressedBy, &r.SuppressReason, &r.SuppressedUntil, &r.IssueRef, &changed); err != nil {
			return nil, fmt.Errorf("candidate: 후보 읽기: %w", err)
		}
		r.ChangedAt = time.Unix(changed, 0).UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("candidate: 후보 읽기: %w", err)
	}
	return out, nil
}

// values는 종류에 딸린 칸이다. 그 종류가 쓰지 않는 칸은 NULL이다.
type values struct{ scope, template, levelMS, slowDays, logCount, logDays any }

func (r Record) values() values {
	if r.Kind == KindLogError {
		// scope는 이름이 없어도 NULL이 아니라 빈 문자열이다.
		return values{scope: r.Scope, template: r.Template, logCount: r.LogCount, logDays: r.LogDays}
	}
	return values{levelMS: r.LevelMS, slowDays: r.SlowDays}
}

func insert(ctx context.Context, tx *sql.Tx, r Record) error {
	kind, err := r.Kind.MarshalText()
	if err != nil {
		return fmt.Errorf("candidate: 후보 종류: %w", err)
	}
	v := r.values()
	if _, err := tx.ExecContext(ctx, `INSERT INTO candidate (fingerprint, kind, service, method, route, scope, template,
		rule_id, state, level_ms, slow_days, log_count, log_days, code_repo, code_ref, first_seen_on, last_seen_on,
		return_count, returned_on, resolved_on, suppressed_by, suppress_reason, suppressed_until, issue_ref, changed_at)
		VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?,
		NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?)`,
		r.Fingerprint, string(kind), r.Service, r.Method, r.Route, v.scope, v.template, r.RuleID, r.State, v.levelMS, v.slowDays,
		v.logCount, v.logDays, r.CodeRepo, r.CodeRef, r.FirstSeenOn, r.LastSeenOn, r.ReturnCount, r.ReturnedOn,
		r.ResolvedOn, r.SuppressedBy, r.SuppressReason, r.SuppressedUntil, r.IssueRef, r.ChangedAt.Unix()); err != nil {
		return fmt.Errorf("candidate: 후보 저장: %w", err)
	}
	return nil
}

// save는 있던 후보의 바뀔 수 있는 칸을 쓴다. r은 query가 읽은 것이거나 insert에 넣은 것이다.
func save(ctx context.Context, tx *sql.Tx, r Record) error {
	v := r.values()
	if _, err := tx.ExecContext(ctx, `UPDATE candidate SET state = ?, method = NULLIF(?, ''), route = NULLIF(?, ''),
		level_ms = ?, slow_days = ?, log_count = ?, log_days = ?, code_repo = NULLIF(?, ''), code_ref = NULLIF(?, ''),
		last_seen_on = ?, return_count = ?, returned_on = NULLIF(?, ''), resolved_on = NULLIF(?, ''),
		suppressed_by = NULLIF(?, ''), suppress_reason = NULLIF(?, ''), suppressed_until = NULLIF(?, ''),
		issue_ref = NULLIF(?, ''), changed_at = ?
		WHERE fingerprint = ?`,
		r.State, r.Method, r.Route, v.levelMS, v.slowDays, v.logCount, v.logDays, r.CodeRepo, r.CodeRef,
		r.LastSeenOn, r.ReturnCount, r.ReturnedOn, r.ResolvedOn,
		r.SuppressedBy, r.SuppressReason, r.SuppressedUntil, r.IssueRef, r.ChangedAt.Unix(), r.Fingerprint); err != nil {
		return fmt.Errorf("candidate: 후보 갱신: %w", err)
	}
	return nil
}

func log(ctx context.Context, tx *sql.Tx, now time.Time, events ...event) error {
	for _, ev := range events {
		if _, err := tx.ExecContext(ctx, `INSERT INTO candidate_event (fingerprint, at, date, from_state, to_state, cause, actor, detail)
			VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, NULLIF(?, ''), NULLIF(?, ''))`,
			ev.record, now.Unix(), ev.date, ev.from, ev.to, ev.cause, ev.actor, ev.detail); err != nil {
			return fmt.Errorf("candidate: 이력 저장: %w", err)
		}
	}
	return nil
}

// List는 states에 드는 후보를 돌려준다. states가 없으면 전부다.
func (s *Store) List(ctx context.Context, states ...State) ([]Record, error) {
	all, err := query(ctx, s.db, "")
	if err != nil || len(states) == 0 {
		return all, err
	}
	return slices.DeleteFunc(all, func(r Record) bool { return !slices.Contains(states, r.State) }), nil
}

// Event는 상태 변경 이력 한 줄이다. 없는 칸은 빈 문자열이다.
type Event struct {
	At                   time.Time
	Date                 string
	From, To             State
	Cause, Actor, Detail string
}

// History는 후보 하나의 이력을 쌓인 순서로 돌려준다.
func (s *Store) History(ctx context.Context, fp string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, COALESCE(date, ''), COALESCE(from_state, ''), to_state, cause,
		COALESCE(actor, ''), COALESCE(detail, '') FROM candidate_event WHERE fingerprint = ? ORDER BY id`, fp)
	if err != nil {
		return nil, fmt.Errorf("candidate: 이력 읽기: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		var ev Event
		var at int64
		if err := rows.Scan(&at, &ev.Date, &ev.From, &ev.To, &ev.Cause, &ev.Actor, &ev.Detail); err != nil {
			return nil, fmt.Errorf("candidate: 이력 읽기: %w", err)
		}
		ev.At = time.Unix(at, 0).UTC()
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("candidate: 이력 읽기: %w", err)
	}
	return out, nil
}

func checkText(name, v string, limit int) error {
	if v == "" || len(v) > limit || !utf8.ValidString(v) || slices.ContainsFunc([]rune(v), unicode.IsControl) {
		return fmt.Errorf("%w: %s는 제어 문자 없는 UTF-8 1~%d바이트", ErrBadDecision, name, limit)
	}
	return nil
}

// decide는 사람의 결정 하나를 반영한다. 지금 상태가 from에 없으면 ErrBadTransition이다.
// edit은 상태에 딸린 칸을 채운다. 거절과 해결의 칸은 먼저 비운다.
func (s *Store) decide(ctx context.Context, fp, by, detail string, to State, from []State, now time.Time, edit func(*Record)) error {
	if err := checkText("by", by, maxNameBytes); err != nil {
		return err
	}
	return s.update(ctx, func(tx *sql.Tx) error {
		found, err := query(ctx, tx, "WHERE fingerprint = ?", fp)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return ErrNotFound
		}
		r := found[0]
		if !slices.Contains(from, r.State) {
			return fmt.Errorf("%w: %s → %s", ErrBadTransition, r.State, to)
		}
		ev := event{record: fp, from: r.State, to: to, cause: causeHuman, actor: by, detail: detail}
		r.State, r.ChangedAt = to, now
		r.ResolvedOn, r.SuppressedBy, r.SuppressReason, r.SuppressedUntil = "", "", "", ""
		if to == StateResolved {
			// 사람이 본 것은 마지막 판정까지라 실행 날짜가 아니라 그 판정 날짜를 적는다.
			if r.ResolvedOn, err = lastDate(ctx, tx, r.RuleID); err != nil {
				return err
			}
		}
		edit(&r)
		if err := save(ctx, tx, r); err != nil {
			return err
		}
		return log(ctx, tx, now, ev)
	})
}

// Suppress는 open 후보를 until(2006-01-02)까지 거절한다. until은 오늘(UTC)부터 180일 안이어야 한다.
func (s *Store) Suppress(ctx context.Context, fp, by, reason, until string, now time.Time) error {
	if err := checkText("reason", reason, maxReasonBytes); err != nil {
		return err
	}
	today := now.UTC().Format(time.DateOnly)
	latest := now.UTC().AddDate(0, 0, maxSuppressDays).Format(time.DateOnly)
	if _, err := time.Parse(time.DateOnly, until); err != nil || until < today || until > latest {
		return fmt.Errorf("%w: until %q는 %s~%s", ErrBadDecision, until, today, latest)
	}
	return s.decide(ctx, fp, by, reason, StateSuppressed, []State{StateOpen}, now, func(r *Record) {
		r.SuppressedBy, r.SuppressReason, r.SuppressedUntil = by, reason, until
	})
}

// MarkIssued는 open 후보에 이슈나 제안의 참조를 붙인다.
func (s *Store) MarkIssued(ctx context.Context, fp, by, ref string, now time.Time) error {
	if err := checkText("ref", ref, maxNameBytes); err != nil {
		return err
	}
	return s.decide(ctx, fp, by, ref, StateIssued, []State{StateOpen}, now, func(r *Record) { r.IssueRef = ref })
}

// Resolve는 open이나 issued 후보를 닫는다. ResolvedOn은 그 규칙을 마지막으로 판정한 날짜다.
func (s *Store) Resolve(ctx context.Context, fp, by, reason string, now time.Time) error {
	if err := checkText("reason", reason, maxReasonBytes); err != nil {
		return err
	}
	return s.decide(ctx, fp, by, reason, StateResolved, []State{StateOpen, StateIssued}, now, func(*Record) {})
}

// Reopen은 suppressed나 resolved 후보를 다시 연다.
func (s *Store) Reopen(ctx context.Context, fp, by, reason string, now time.Time) error {
	if err := checkText("reason", reason, maxReasonBytes); err != nil {
		return err
	}
	return s.decide(ctx, fp, by, reason, StateOpen, []State{StateSuppressed, StateResolved}, now, func(*Record) {})
}

// lastDate는 규칙을 마지막으로 판정한 날짜다. 없으면 빈 문자열이다.
func lastDate(ctx context.Context, tx *sql.Tx, ruleID string) (string, error) {
	var date string
	err := tx.QueryRowContext(ctx, "SELECT date FROM evaluation WHERE rule_id = ?", ruleID).Scan(&date)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("candidate: 마지막 판정 읽기: %w", err)
	}
	return date, nil
}
