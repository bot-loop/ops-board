// Command accessgen은 합성 접근 로그 파일을 만든다.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/bot-loop/ops-board/local/accesslog"
)

func main() {
	os.Exit(run(os.Args[1:], time.Now(), os.Stderr))
}

// run의 종료 코드는 0 성공, 1 파일 쓰기 실패, 2 인자 오류다.
func run(args []string, now time.Time, stderr io.Writer) int {
	out, data, err := generate(args, now, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "accessgen:", err)
		return 2
	}
	err = os.MkdirAll(filepath.Dir(out), 0o755)
	if err == nil {
		err = os.WriteFile(out, data, 0o644)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "accessgen:", err)
		return 1
	}
	return 0
}

// generate는 인자를 읽어 파일 경로와 내용을 만든다.
func generate(args []string, now time.Time, stderr io.Writer) (string, []byte, error) {
	fs := flag.NewFlagSet("accessgen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "쓸 파일 (필수)")
	seed := fs.Uint64("seed", 1, "난수 시드")
	hops := fs.Int("hops", 0, "게이트웨이 앞 프록시 수 (0~2)")
	end := fs.String("end", "", "창의 끝, RFC 3339 (기본: 지금 시각의 분)")
	window := fs.Duration("window", 5*time.Minute, "창 길이")
	normal := fs.Int("normal", 50, "보통 클라이언트 수")
	attacker := fs.String("attacker", "203.0.113.7", "공격자 주소")
	path := fs.String("path", "/login", "공격 경로")
	requests := fs.Int("requests", 200, "공격 요청 수")
	status := fs.Int("status", 401, "공격 요청의 응답 코드")
	forged := fs.String("forged-xff", "", "공격자가 보낸 X-Forwarded-For")
	if err := fs.Parse(args); err != nil {
		return "", nil, err
	}
	if fs.NArg() > 0 {
		return "", nil, fmt.Errorf("모르는 인자 %q", fs.Arg(0))
	}
	if *out == "" {
		return "", nil, errors.New("--out이 필요함")
	}
	to := now.Truncate(time.Minute)
	if *end != "" {
		var err error
		if to, err = time.Parse(time.RFC3339, *end); err != nil {
			return "", nil, fmt.Errorf("--end: %w", err)
		}
	}
	ip, err := netip.ParseAddr(*attacker)
	if err != nil {
		return "", nil, fmt.Errorf("--attacker: %w", err)
	}
	var buf bytes.Buffer
	err = accesslog.Write(&buf, accesslog.Options{
		Seed: *seed, From: to.Add(-*window), Window: *window, Hops: *hops, Normal: *normal,
		Attackers: []accesslog.Attacker{{IP: ip, Path: *path, Requests: *requests, Status: *status, ForgedXFF: *forged}},
	})
	return *out, buf.Bytes(), err
}
