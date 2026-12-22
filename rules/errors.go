package rules

import "errors"

var (
	ErrBadRule        = errors.New("rules: 잘못된 규칙 파일")
	ErrBadDate        = errors.New("rules: 날짜 형식은 2006-01-02")
	ErrNotBusinessDay = errors.New("rules: 업무일이 아님")
	ErrDayOpen        = errors.New("rules: 업무 시간대가 아직 닫히지 않음")
	ErrBadKnown       = errors.New("rules: 쓸 수 없는 known_issues 파일")
	ErrBadOwners      = errors.New("rules: 잘못된 cache_owners 파일")
)
