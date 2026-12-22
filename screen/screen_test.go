package screen

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

const (
	host = "127.0.0.1:20081"
	fp   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

type fixed struct {
	page Page
	err  error
}

func (f fixed) List(context.Context) (Page, error) { return f.page, f.err }

func (f fixed) Detail(_ context.Context, got string) (Page, error) {
	if got != fp {
		return Page{}, ErrNotFound
	}
	return f.page, f.err
}

func slow(route string) candidate.Record {
	return candidate.Record{Fingerprint: fp, Key: sketch.Key{Service: "demo-shop", Method: "GET", Route: route},
		RuleID: "always-slow", State: candidate.StateOpen, LevelMS: 300, SlowDays: 7,
		FirstSeenOn: "2026-12-18", LastSeenOn: "2026-12-21", ReturnCount: 2}
}

func sample() Page {
	at := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	old := slow("/old")
	old.State = candidate.StateResolved
	logged := candidate.Record{Fingerprint: fp, Kind: candidate.KindLogError, Key: sketch.Key{Service: "worker"},
		State: candidate.StateOpen, Scope: "job", Template: "payment * failed", LogCount: 12, LogDays: 3}
	return Page{
		Collect:    Collect{Readable: true, Freshness: rules.Freshness{LastRun: at, Received: 4321}},
		ShowAlerts: true,
		Alerts:     []alert.Occurrence{{Severity: alert.Page, RuleID: "slo-burn", Subject: "demo-shop-latency", FiredAt: at}},
		Candidates: []candidate.Record{old, slow("/orders/{id}"), logged},
		Candidate:  slow("/orders/{id}"),
		History:    []candidate.Event{{At: at, Date: "2026-12-18", To: candidate.StateOpen, Cause: "rule", Actor: "kim", Detail: "처음"}},
		Evidence: &Evidence{AsOf: "2026-12-22T00:30:00Z", Evidence: evidence.Evidence{Status: evidence.StatusOK,
			Samples: []evidence.Sample{{TraceID: "abc123", Date: "2026-12-21", DurationMS: 412.5,
				TopSpans:   []evidence.TopSpan{{Service: "stock", Name: "GET /stock/{id}", Spans: 6, SelfMS: 300}},
				Sequential: []evidence.Repetition{{Service: "demo-shop", Name: "SELECT item", Calls: 6, TotalMS: 280, OnCriticalPath: true}},
			}}}},
	}
}

func request(t *testing.T, l Loader, proposalBase, method, path, hostHeader string) *httptest.ResponseRecorder {
	t.Helper()
	h, err := Handler(l, host, proposalBase)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), method, "http://"+host+path, nil)
	r.Host = hostHeader
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func body(t *testing.T, p Page, path string) string {
	t.Helper()
	w := request(t, fixed{page: p}, "", http.MethodGet, path, host)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatal(w.Code, w.Body)
	}
	return w.Body.String()
}

func contains(t *testing.T, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Errorf("%q 없음:\n%s", p, s)
		}
	}
}

func TestListRenders(t *testing.T) {
	got := body(t, sample(), "/")
	contains(t, got, "<p>정상</p>", "2026-12-22T00:00:00Z", "4321개", "demo-shop-latency", "<td>page</td>",
		`href="/candidate/`+fp+`"`, "GET /orders/{id}", "p50 300ms 이상, 느린 날 7일", "2026-12-18", "2026-12-21", "<td>2</td>",
		"log_error", "slow_endpoint", "job payment * failed", "12건, 3일")
	if strings.Contains(got, "후보 수를 믿을 수 없음") {
		t.Error("정상인데 경고")
	}
	if open, resolved := strings.Index(got, "<h3>open</h3>"), strings.Index(got, "<h3>resolved</h3>"); open < 0 || resolved < open {
		t.Errorf("묶음 순서: %d %d", open, resolved)
	}
	empty := body(t, Page{Collect: sample().Collect}, "/")
	contains(t, empty, "후보 없음")
	if strings.Contains(empty, "열린 알림") {
		t.Error("알림 저장소가 없는데 알림 절")
	}
}

func TestDetailRenders(t *testing.T) {
	path := "/candidate/" + fp
	got := body(t, sample(), path)
	contains(t, got, "GET /orders/{id}", "p50 300ms 이상", "2026-12-22T00:30:00Z", "abc123", "412.5ms", "GET /stock/{id}",
		"SELECT item", "<td>위</td>", "<td>rule</td>", "<td>kim</td>", "<td>처음</td>",
		"opsboard propose issue", "--fingerprint "+fp)
	if strings.Contains(got, "근거 없음") || strings.Contains(got, "이슈 제안 만들기") {
		t.Error(got)
	}
	linked := request(t, fixed{page: sample()}, "https://bot.example.com/propose", http.MethodGet, path, host).Body.String()
	contains(t, linked, `href="https://bot.example.com/propose?candidate=`+fp+`"`)
	if strings.Contains(linked, "opsboard propose issue") {
		t.Error("링크와 명령이 함께 있음")
	}
	local := request(t, fixed{page: sample()}, "http://127.0.0.1:20999/p", http.MethodGet, path, host).Body.String()
	contains(t, local, `href="http://127.0.0.1:20999/p?candidate=`+fp+`"`)

	p := sample()
	p.Evidence, p.Candidate.State = nil, candidate.StateSuppressed
	none := body(t, p, path)
	contains(t, none, "근거 없음", "open 후보만 제안할 수 있음")
	if strings.Contains(none, "opsboard propose issue") {
		t.Error("open이 아닌데 명령")
	}
	for _, missing := range []string{"/candidate/unknown", "/candidate/", "/other", "/candidate/" + fp + "/x"} {
		if w := request(t, fixed{page: sample()}, "", http.MethodGet, missing, host); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", missing, w.Code)
		}
	}
}

func TestEscapesRoute(t *testing.T) {
	for name, c := range map[string]struct {
		payload string
		set     func(*Page, string)
		path    string
	}{
		"script_tag": {"<script>alert(1)</script>", func(p *Page, v string) {
			p.Candidates = []candidate.Record{slow(v)}
		}, "/"},
		"attribute_quote": {`/x" onmouseover="alert(1)`, func(p *Page, v string) {
			p.Candidates = []candidate.Record{slow(v)}
		}, "/"},
		"template_text": {"<img src=x onerror=alert(1)>", func(p *Page, v string) {
			p.Candidate = candidate.Record{Fingerprint: fp, Kind: candidate.KindLogError, State: candidate.StateOpen, Template: v}
		}, "/candidate/" + fp},
		"span_name": {"<svg onload=alert(1)>", func(p *Page, v string) {
			p.Evidence.Samples[0].TopSpans[0].Name = v
		}, "/candidate/" + fp},
	} {
		t.Run(name, func(t *testing.T) {
			p := sample()
			c.set(&p, c.payload)
			got := body(t, p, c.path)
			if strings.Contains(got, c.payload) {
				t.Errorf("그대로 출력됨:\n%s", got)
			}
			// 값이 빠져서 통과하는 것을 막는다.
			contains(t, got, "alert(1)")
		})
	}
}

func TestListWarnsWhenCollectStopped(t *testing.T) {
	p := sample()
	p.Collect.Code = rules.CodeCollectStopped
	for _, path := range []string{"/", "/candidate/" + fp} {
		contains(t, body(t, p, path), "후보 수를 믿을 수 없음", "collect_stopped")
	}
}

func TestListWarnsWhenCollectUnreadable(t *testing.T) {
	p := sample()
	p.Collect = Collect{}
	got := body(t, p, "/")
	contains(t, got, "수집 상태를 읽지 못함")
	if strings.Contains(got, "<p>정상</p>") {
		t.Error("읽지 못했는데 정상")
	}
}

func TestRejectsMethods(t *testing.T) {
	for name, method := range map[string]string{"post": http.MethodPost, "delete": http.MethodDelete} {
		t.Run(name, func(t *testing.T) {
			w := request(t, fixed{page: sample()}, "", method, "/", host)
			if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
				t.Error(w.Code, w.Header())
			}
		})
	}
	if w := request(t, fixed{page: sample()}, "", http.MethodHead, "/", host); w.Code != http.StatusOK {
		t.Error(w.Code)
	}
}

func TestRejectsForeignHost(t *testing.T) {
	for _, h := range []string{"example.com", "localhost:20081", "127.0.0.1", "127.0.0.1:20082"} {
		w := request(t, fixed{page: sample()}, "", http.MethodGet, "/", h)
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "demo-shop") {
			t.Error(h, w.Code)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	ok := request(t, fixed{page: sample()}, "", http.MethodGet, "/", host)
	_, rest, found := strings.Cut(ok.Body.String(), "<style>")
	css, _, closed := strings.Cut(rest, "</style>")
	if !found || !closed || !strings.Contains(css, ".warn") {
		t.Fatal(ok.Body)
	}
	// 브라우저는 style 요소의 글 그대로를 해시한다.
	sum := sha256.Sum256([]byte(css))
	want := map[string]string{
		"Content-Security-Policy": "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
			"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "no-store",
	}
	detail := request(t, fixed{page: sample()}, "", http.MethodGet, "/candidate/"+fp, host)
	contains(t, detail.Body.String(), "<style>"+css+"</style>")
	for name, w := range map[string]*httptest.ResponseRecorder{
		"list": ok, "detail": detail,
		"forbidden": request(t, fixed{}, "", http.MethodGet, "/", "example.com"),
		"error":     request(t, fixed{err: errors.New("x")}, "", http.MethodGet, "/", host),
	} {
		for k, v := range want {
			if got := w.Header().Get(k); got != v {
				t.Errorf("%s %s = %q", name, k, got)
			}
		}
	}
}

func TestHandlerRejectsProposalBase(t *testing.T) {
	for name, base := range map[string]string{
		"javascript":    "javascript:alert(1)",
		"http_remote":   "http://example.com/p",
		"userinfo":      "https://user:secret@example.com/p",
		"query":         "https://example.com/p?a=1",
		"empty_query":   "https://example.com/p?",
		"fragment":      "https://example.com/p#a",
		"no_host":       "https:///p",
		"relative":      "/propose",
		"http_name":     "http://localhost:20999/p",
		"unparseable":   "https://[::1",
		"opaque_scheme": "https:example.com",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Handler(fixed{}, host, base); err == nil {
				t.Errorf("%q를 받음", base)
			} else if strings.Contains(err.Error(), "secret") {
				t.Error("비밀번호가 오류에 있음")
			}
		})
	}
}

func TestErrorPageOmitsPath(t *testing.T) {
	err := errors.New("open /var/lib/ops-board/candidates.db: unable to open database file")
	for _, path := range []string{"/", "/candidate/" + fp} {
		w := request(t, fixed{err: err}, "", http.MethodGet, path, host)
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "ops-board") ||
			strings.Contains(w.Body.String(), "database") {
			t.Error(w.Code, w.Body)
		}
	}
}
