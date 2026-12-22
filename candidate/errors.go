package candidate

import "errors"

var (
	ErrStaleDate     = errors.New("candidate: 마지막 판정보다 이른 날짜")
	ErrNotFound      = errors.New("candidate: 모르는 지문")
	ErrBadTransition = errors.New("candidate: 지금 상태에서 할 수 없는 변경")
	ErrBadDecision   = errors.New("candidate: 잘못된 결정 값")
)
