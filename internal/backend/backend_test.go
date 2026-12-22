package backend

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func client(t *testing.T, token string, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func reason(t *testing.T, err error) string {
	t.Helper()
	var backend *Error
	if !errors.Is(err, ErrBackend) || !errors.As(err, &backend) {
		t.Fatalf("err = %v", err)
	}
	return backend.Reason
}

func TestGetSendsQueryAndToken(t *testing.T) {
	var got string
	c := client(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.String() + " " + r.Header.Get("Authorization")
		_, _ = io.WriteString(w, "body")
	})
	body, err := c.Get(t.Context(), url.Values{"q": {"a b"}}, "api", "v1", "query")
	if err != nil || string(body) != "body" || got != "GET /api/v1/query?q=a+b Bearer secret" {
		t.Fatal(string(body), got, err)
	}
}

func TestRejectsTokenOverHTTP(t *testing.T) {
	for _, u := range []string{"http://prom.example:9090", "http://localhost:9090", "http://127.0.0.2:9090", "http://127.0.0.1.example"} {
		if _, err := New(u, "secret", nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", u, err)
		}
		if _, err := New(u, "", nil); err != nil {
			t.Errorf("토큰 없는 %s: %v", u, err)
		}
	}
	for _, u := range []string{"https://prom.example", "http://127.0.0.1:20090"} {
		if _, err := New(u, "secret", nil); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestNewRejectsURL(t *testing.T) {
	for _, u := range []string{"", "prom:9090", "ftp://prom", "http://", "http://u:pw-value@prom", "http://prom?x=1", "http://prom#x", "http://%zz"} {
		if _, err := New(u, "", nil); err == nil || strings.Contains(err.Error(), "pw-value") {
			t.Errorf("%q: err = %v", u, err)
		}
	}
}

func TestDoesNotFollowRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("리다이렉트를 따라감") }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	t.Cleanup(srv.Close)
	given := &http.Client{}
	c, err := New(srv.URL, "secret", given)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(t.Context(), nil); reason(t, err) != "http_302" {
		t.Fatalf("err = %v", err)
	}
	if given.CheckRedirect != nil {
		t.Error("받은 client를 바꿈")
	}
}

func TestErrorOmitsAddressAndToken(t *testing.T) {
	const token = "secret-token"
	echo := client(t, token, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, r.Header.Get("Authorization"))
	})
	gone := httptest.NewServer(nil)
	gone.Close()
	down, err := New(gone.URL+"/"+token, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	for c, want := range map[*Client]string{echo: "http_400", down: "connect"} {
		_, err := c.Get(t.Context(), nil)
		if reason(t, err) != want || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("err = %v", err)
		}
	}
}

func TestRejectsOversizedBody(t *testing.T) {
	respond := func(n int) *Client {
		return client(t, "", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, strings.Repeat(" ", n)) })
	}
	if _, err := respond(maxResponseBytes).Get(t.Context(), nil); err != nil {
		t.Fatalf("상한과 같은 길이: %v", err)
	}
	if _, err := respond(maxResponseBytes+1).Get(t.Context(), nil); reason(t, err) != "too_large" {
		t.Fatalf("err = %v", err)
	}
}

func TestTimeout(t *testing.T) {
	// 머리글 앞과 본문 중간에서 멈추는 두 경우
	for name, head := range map[string]bool{"header": false, "body": true} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			c := client(t, "", func(w http.ResponseWriter, _ *http.Request) {
				if head {
					_, _ = io.WriteString(w, "{")
					w.(http.Flusher).Flush()
				}
				<-release
			})
			t.Cleanup(func() { close(release) }) // 서버를 닫기 전에 handler를 끝낸다
			if c.timeout != 30*time.Second {
				t.Fatalf("timeout = %v", c.timeout)
			}
			c.timeout = 50 * time.Millisecond
			_, err := c.Get(context.Background(), nil)
			if reason(t, err) != "timeout" {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
