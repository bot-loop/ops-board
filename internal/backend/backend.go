// Package backend는 관측 백엔드의 HTTP API를 GET으로만 읽는다.
// 계약은 docs/design/v0.2.md의 #8 「조회」 절에 있다.
package backend

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	requestTimeout   = 30 * time.Second
	maxResponseBytes = 32 << 20
)

// 조회 실패의 코드다. 200 밖 응답은 http_<상태 코드>다.
const (
	ReasonTimeout     = "timeout"
	ReasonConnect     = "connect"
	ReasonBadResponse = "bad_response"
	ReasonTooLarge    = "too_large"
)

var ErrBackend = errors.New("backend: 관측 저장소 조회 실패")

// Error는 ErrBackend의 원인 코드다. 주소, 토큰, 응답 본문을 담지 않는다.
type Error struct{ Reason string }

func (e *Error) Error() string { return ErrBackend.Error() + ": " + e.Reason }

// Is는 errors.Is(err, ErrBackend)를 만족시킨다.
func (e *Error) Is(target error) bool { return target == ErrBackend }

// Client는 백엔드 한 곳을 읽는다.
type Client struct {
	base    *url.URL
	token   string
	client  http.Client
	timeout time.Duration
}

// New는 client를 복사해 쓰며 리다이렉트를 따라가지 않는다. client가 nil이면 기본값이다.
// token이 있으면 https나 127.0.0.1 주소만 받는다. 오류에는 주소와 토큰을 넣지 않는다.
func New(baseURL, token string, client *http.Client) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("주소는 쿼리 없는 http(s) URL")
	}
	if u.User != nil {
		return nil, errors.New("주소에 자격을 넣지 않음. 토큰 환경 변수를 씀")
	}
	if token != "" && u.Scheme != "https" && u.Hostname() != "127.0.0.1" {
		return nil, errors.New("토큰은 https나 127.0.0.1 주소에만 보냄")
	}
	c := &Client{base: u, token: token, timeout: requestTimeout}
	if client != nil {
		c.client = *client
	}
	c.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, nil
}

// Get은 200 응답의 본문을 돌려준다. 실패는 *Error다.
func (c *Client) Get(ctx context.Context, query url.Values, path ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	u := c.base.JoinPath(path...)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, &Error{ReasonConnect}
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	// 전송 오류의 문구에는 주소가 들어 있어 코드만 남긴다.
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, transportError(err, ReasonConnect)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{"http_" + strconv.Itoa(resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, transportError(err, ReasonBadResponse)
	}
	if len(body) > maxResponseBytes {
		return nil, &Error{ReasonTooLarge}
	}
	return body, nil
}

func transportError(err error, otherwise string) error {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return &Error{ReasonTimeout}
	}
	return &Error{otherwise}
}
