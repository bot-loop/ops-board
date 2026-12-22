// Package export는 닫힌 시간 창을 ops-board.endpoint_window.v1 JSON Lines로 낸다.
// 형식은 docs/design/tasks/ops-board-2.md에 있다. 필드를 더하거나 뜻을 바꾸면 v2로 올린다.
package export

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

// Schema는 내보내기 형식의 이름이다.
const Schema = "ops-board.endpoint_window.v1"

// DefaultGrace는 창이 끝난 뒤 늦은 span을 기다리는 시간이다.
const DefaultGrace = 5 * time.Minute

var (
	ErrWindowOpen = errors.New("export: 닫히지 않은 창")
	ErrBadOptions = errors.New("export: 잘못된 옵션")
)

// Options는 내보낼 범위와 파일 권한이다.
type Options struct {
	From, To time.Time     // 정시, [From, To)
	AsOf     time.Time     // 내보내는 시각. 창이 닫혔는지 판단하는 기준
	Grace    time.Duration // 0 이상. 0은 유예 없음
	Mode     fs.FileMode   // WriteFile만 씀. 0600, 0640, 0644. 0은 0600
}

// Summary는 쓴 내용의 요약이다.
type Summary struct {
	Rows, EmptyWindows int // EmptyWindows는 received_spans가 0인 창 수
}

type header struct {
	Type             string         `json:"type"`
	Schema           string         `json:"schema"`
	AsOf             string         `json:"as_of"`
	From             string         `json:"from"`
	To               string         `json:"to"`
	RelativeAccuracy float64        `json:"relative_accuracy"`
	CountBasis       string         `json:"count_basis"`
	Rows             int            `json:"rows"`
	Windows          []headerWindow `json:"windows"`
}

type headerWindow struct {
	Start     string `json:"window_start"`
	End       string `json:"window_end"`
	Received  int64  `json:"received_spans"`
	Accepted  int64  `json:"accepted_spans"`
	NoService int64  `json:"rejected_no_service"`
	NoRoute   int64  `json:"rejected_no_route"`
	RawRoute  int64  `json:"rejected_raw_route"`
	NoMethod  int64  `json:"rejected_no_method"`
	KeyLimit  int64  `json:"dropped_key_limit"`
}

type windowLine struct {
	Type     string  `json:"type"`
	Service  string  `json:"service"`
	Method   string  `json:"method"`
	Route    string  `json:"route"`
	Start    string  `json:"window_start"`
	End      string  `json:"window_end"`
	Revision int64   `json:"revision"`
	Requests int64   `json:"request_count"`
	Errors   int64   `json:"error_count"`
	P50      float64 `json:"p50_ms"`
	P99      float64 `json:"p99_ms"`
}

// LastClosed는 asOf-grace를 정시로 내린 값이다. Options.To의 최댓값이다.
func LastClosed(asOf time.Time, grace time.Duration) time.Time {
	return asOf.Add(-grace).UTC().Truncate(time.Hour)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func millis(x float64) float64 { return math.Round(x*1000) / 1000 }

// Write는 저장소를 다 읽고 검증한 뒤 쓰기 시작한다.
func Write(ctx context.Context, w io.Writer, s *sketch.Store, o Options) (Summary, error) {
	if o.Grace < 0 || o.AsOf.IsZero() {
		return Summary{}, fmt.Errorf("%w: grace %s, as_of %s", ErrBadOptions, o.Grace, stamp(o.AsOf))
	}
	if last := LastClosed(o.AsOf, o.Grace); o.To.After(last) {
		return Summary{}, fmt.Errorf("%w: to %s, 마지막으로 닫힌 시각 %s", ErrWindowOpen, stamp(o.To), stamp(last))
	}
	snap, err := s.Snapshot(ctx, o.From, o.To)
	if err != nil {
		return Summary{}, err
	}

	sum := Summary{Rows: len(snap.Windows)}
	h := header{
		Type: "header", Schema: Schema, AsOf: stamp(o.AsOf), From: stamp(o.From), To: stamp(o.To),
		RelativeAccuracy: snap.RelativeAccuracy, CountBasis: "received_server_spans", Rows: sum.Rows,
	}
	for _, st := range snap.Stats {
		if st.Received == 0 {
			sum.EmptyWindows++
		}
		h.Windows = append(h.Windows, headerWindow{
			Start: stamp(st.Start), End: stamp(st.Start.Add(time.Hour)),
			Received: st.Received, Accepted: st.Accepted, NoService: st.NoService, NoRoute: st.NoRoute,
			RawRoute: st.RawRoute, NoMethod: st.NoMethod, KeyLimit: st.KeyLimit,
		})
	}

	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(h); err != nil {
		return Summary{}, fmt.Errorf("export: 머리글 쓰기: %w", err)
	}
	for _, v := range snap.Windows {
		line := windowLine{
			Type: "window", Service: v.Service, Method: v.Method, Route: v.Route,
			Start: stamp(v.Start), End: stamp(v.Start.Add(time.Hour)),
			Revision: v.Revision, Requests: v.Requests, Errors: v.Errors, P50: millis(v.P50), P99: millis(v.P99),
		}
		if err := enc.Encode(line); err != nil {
			return Summary{}, fmt.Errorf("export: 창 줄 쓰기: %w", err)
		}
	}
	if err := bw.Flush(); err != nil {
		return Summary{}, fmt.Errorf("export: 쓰기: %w", err)
	}
	return sum, nil
}

// WriteFile은 같은 디렉터리의 임시 파일에 쓰고 권한을 맞춘 뒤 fsync하고 이름을 바꾼다.
// 실패하면 임시 파일을 지우고 기존 파일을 그대로 둔다.
func WriteFile(ctx context.Context, path string, s *sketch.Store, o Options) (sum Summary, err error) {
	mode := o.Mode
	switch mode {
	case 0:
		mode = 0o600
	case 0o600, 0o640, 0o644:
	default:
		return Summary{}, fmt.Errorf("%w: 파일 권한 %v", ErrBadOptions, mode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return Summary{}, fmt.Errorf("export: 임시 파일: %w", err)
	}
	defer func() {
		if err != nil {
			sum = Summary{}
			// Close를 이미 했으면 두 번째 Close 오류는 버린다. 원래 오류가 먼저다.
			_ = tmp.Close()
			if rmErr := os.Remove(tmp.Name()); rmErr != nil {
				err = errors.Join(err, fmt.Errorf("export: 임시 파일 지우기: %w", rmErr))
			}
		}
	}()
	if sum, err = Write(ctx, tmp, s, o); err != nil {
		return sum, err
	}
	// CreateTemp의 권한은 umask의 영향을 받으므로 이름을 바꾸기 전에 직접 정한다.
	if err := tmp.Chmod(mode); err != nil {
		return sum, fmt.Errorf("export: 권한: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return sum, fmt.Errorf("export: fsync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return sum, fmt.Errorf("export: 닫기: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return sum, fmt.Errorf("export: 이름 바꾸기: %w", err)
	}
	return sum, nil
}
