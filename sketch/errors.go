package sketch

import (
	"errors"

	"github.com/bot-loop/ops-board/internal/otlp"
)

// 오류 문구에는 문서 내용, 라우트, 서비스 이름을 넣지 않는다.
var (
	ErrBadConfig        = errors.New("sketch: 설정 값이 범위 밖")
	ErrSchemaVersion    = errors.New("sketch: 알 수 없는 저장소 스키마")
	ErrAccuracyMismatch = errors.New("sketch: 저장된 상대 오차가 설정과 다름")
	ErrBadDocument      = otlp.ErrBadDocument
	ErrDocumentTooLarge = errors.New("sketch: 문서 한 줄이 상한을 넘음")
	ErrBadRange         = errors.New("sketch: 잘못된 시간 범위")
	ErrCorruptSketch    = errors.New("sketch: 저장된 스케치가 깨짐")
	ErrRawRoute         = errors.New("sketch: 라우트 템플릿이 아닌 경로")
)
