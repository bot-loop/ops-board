package block

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"time"
)

// Request는 클라이언트까지 정한 요청 하나다.
type Request struct {
	At     time.Time
	Client netip.Addr
	Path   string
	Status int
}

// Reader는 [from, to)의 줄을 읽어 emit에 넘기고 버린 줄을 이유별로 센다.
// too_long, malformed, bad_time은 시각을 모르므로 창과 상관없이 센다.
type Reader struct {
	Records, LongPaths int64 // 클라이언트까지 정한 줄, 그 가운데 경로가 상한을 넘은 줄
	Dropped            map[Drop]int64

	chain    Chain
	from, to time.Time
	emit     func(Request)
}

// NewReader는 설정이 잘못됐거나 from이 to보다 늦으면 오류를 낸다.
func NewReader(c Chain, from, to time.Time, emit func(Request)) (*Reader, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if from.After(to) {
		return nil, errors.New("block: 창의 시작이 끝보다 늦음")
	}
	return &Reader{Dropped: map[Drop]int64{}, chain: c, from: from, to: to, emit: emit}, nil
}

// Read는 src를 끝까지 읽는다. 여러 파일에 이어서 부를 수 있다. 오류는 읽기 실패와 ctx 중단뿐이다.
func (r *Reader) Read(ctx context.Context, src io.Reader) error {
	// src를 감싸 더 큰 bufio.Reader가 와도 그대로 쓰지 않게 한다. 버퍼 크기가 곧 줄 상한이다.
	br := bufio.NewReaderSize(struct{ io.Reader }{src}, MaxLineBytes+1)
	skipping := false // 상한을 넘은 줄의 남은 부분을 버리는 중
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk, err := br.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full && !errors.Is(err, io.EOF) {
			return fmt.Errorf("block: 접근 로그 읽기: %w", err)
		}
		switch {
		case skipping:
		case full:
			r.Dropped[DropTooLong]++
		default:
			r.line(bytes.TrimSuffix(chunk, []byte("\n")))
		}
		skipping = full
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func (r *Reader) line(data []byte) {
	if len(bytes.TrimSpace(data)) == 0 {
		return
	}
	l, drop := ParseLine(data)
	timed := drop != DropMalformed && drop != DropBadTime
	if timed && (l.At.Before(r.from) || !l.At.Before(r.to)) {
		return
	}
	var client netip.Addr
	if drop == "" {
		client, drop = r.chain.Client(l.Peer, l.ForwardedFor)
	}
	if drop != "" {
		r.Dropped[drop]++
		return
	}
	r.Records++
	if l.LongPath {
		r.LongPaths++
	}
	r.emit(Request{At: l.At, Client: client, Path: l.Path, Status: l.Status})
}
