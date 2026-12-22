// Package sketch는 OTLP JSON span을 시간 창과 (서비스, 메서드, 라우트 템플릿)별 DDSketch로 SQLite에 누적한다.
// 계약은 docs/design/tasks/ops-board-2.md에 있다.
package sketch

import (
	"fmt"
	"time"
)

// Config는 저장소 설정이다. RelativeAccuracy는 저장소를 만든 뒤 바꿀 수 없다.
type Config struct {
	RelativeAccuracy  float64 // 0보다 크고 1보다 작음
	MaxKeysPerWindow  int     // 1 이상
	MaxKeysPerService int     // 1 이상, MaxKeysPerWindow 이하
	// 창마다, 그리고 그 안의 서비스마다 받는 캐시 접두사 수. 1 이상, 서비스 값은 창 값 이하
	MaxCachePrefixesPerWindow  int
	MaxCachePrefixesPerService int
	Retention                  time.Duration // 1시간 이상
	FutureSkew                 time.Duration // 0 이상
	MaxDocumentBytes           int           // 1 이상
}

// DefaultConfig는 설계 문서 「정한 값」 표의 설정이다.
func DefaultConfig() Config {
	return Config{
		RelativeAccuracy:           0.01,
		MaxKeysPerWindow:           2000,
		MaxKeysPerService:          300,
		MaxCachePrefixesPerWindow:  500,
		MaxCachePrefixesPerService: 50,
		Retention:                  35 * 24 * time.Hour,
		FutureSkew:                 5 * time.Minute,
		MaxDocumentBytes:           32 << 20,
	}
}

func (c Config) validate() error {
	// NaN도 거부하도록 범위 안인지를 묻는다.
	if !(c.RelativeAccuracy > 0 && c.RelativeAccuracy < 1) ||
		c.MaxKeysPerWindow < 1 ||
		c.MaxKeysPerService < 1 || c.MaxKeysPerService > c.MaxKeysPerWindow ||
		c.MaxCachePrefixesPerWindow < 1 ||
		c.MaxCachePrefixesPerService < 1 || c.MaxCachePrefixesPerService > c.MaxCachePrefixesPerWindow ||
		c.Retention < time.Hour ||
		c.FutureSkew < 0 ||
		c.MaxDocumentBytes < 1 {
		return fmt.Errorf("%w: %+v", ErrBadConfig, c)
	}
	return nil
}
