// Package screen은 이슈 후보와 근거를 보이는 읽기 전용 HTTP 화면이다.
// 값만 받고 저장소를 열지 않는다. 계약은 docs/design/v0.2.md의 #11 절에 있다.
package screen

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/rules"
)

// ErrNotFound는 Detail이 모르는 지문을 받았을 때 돌려준다.
var ErrNotFound = errors.New("screen: 없는 후보")

// Page는 화면에 넣을 값이다. 목록과 상세가 같은 타입을 쓴다.
type Page struct {
	Collect Collect

	// 목록
	ShowAlerts bool // 알림 저장소를 줬는지
	Alerts     []alert.Occurrence
	Candidates []candidate.Record

	// 상세
	Candidate candidate.Record
	History   []candidate.Event
	Evidence  *Evidence // nil이면 근거 없음
}

// Collect는 수집 상태다. Readable이 false면 나머지 값은 없다.
type Collect struct {
	Readable bool
	rules.Freshness
}

// Evidence는 candidates 결과 파일에서 읽은 후보 하나의 근거다.
type Evidence struct {
	AsOf string
	evidence.Evidence
}

// Loader는 요청마다 화면의 값을 읽는다. 오류 원인은 화면에 내지 않으므로 Loader가 남긴다.
type Loader interface {
	List(ctx context.Context) (Page, error)
	Detail(ctx context.Context, fp string) (Page, error)
}

// states는 목록에서 묶음을 보이는 순서다.
var states = []candidate.State{candidate.StateOpen, candidate.StateIssued, candidate.StateSuppressed, candidate.StateResolved}

type group struct {
	State      candidate.State
	Candidates []candidate.Record
}

// Groups는 후보를 상태별로 묶는다. 빈 묶음은 뺀다.
func (p Page) Groups() []group {
	var out []group
	for _, s := range states {
		g := group{State: s}
		for _, c := range p.Candidates {
			if c.State == s {
				g.Candidates = append(g.Candidates, c)
			}
		}
		if len(g.Candidates) > 0 {
			out = append(out, g)
		}
	}
	return out
}

var (
	//go:embed list.html detail.html
	pages embed.FS
	//go:embed style.css
	style string
)

var templates = parse()

func parse() *template.Template {
	t := template.New("").Funcs(template.FuncMap{
		"stamp": func(t time.Time) string {
			if t.IsZero() {
				return "없음"
			}
			return t.UTC().Format(time.RFC3339)
		},
		"kind": func(k candidate.Kind) (string, error) {
			b, err := k.MarshalText()
			return string(b), err
		},
		"target": target,
		"value":  value,
	})
	// 스타일은 이 저장소의 파일이라 템플릿 글에 그대로 넣는다. 값으로 넣으려면 이스케이프를 우회하는 타입이 필요하다.
	template.Must(t.New("style").Parse("<style>" + style + "</style>"))
	return template.Must(t.ParseFS(pages, "list.html", "detail.html"))
}

// target은 후보가 가리키는 곳이다. 로그 후보는 메서드와 라우트가 없을 수 있다.
func target(c candidate.Record) string {
	endpoint := strings.TrimSpace(c.Method + " " + c.Route)
	if c.Kind != candidate.KindLogError {
		return endpoint
	}
	return strings.TrimSpace(endpoint + " " + c.Scope + " " + c.Template)
}

func value(c candidate.Record) string {
	if c.Kind == candidate.KindLogError {
		return fmt.Sprintf("%d건, %d일", c.LogCount, c.LogDays)
	}
	return fmt.Sprintf("p50 %gms 이상, 느린 날 %d일", c.LevelMS, c.SlowDays)
}

// contentSecurityPolicy는 style.css 하나만 허용한다.
func contentSecurityPolicy() string {
	sum := sha256.Sum256([]byte(style))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

// checkProposalBase는 링크로 걸어도 되는 주소만 통과시킨다.
func checkProposalBase(base string) error {
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Errorf("screen: 제안 주소: %w", err)
	}
	remote := u.Scheme == "https" && u.Hostname() != ""
	local := u.Scheme == "http" && u.Hostname() == "127.0.0.1"
	if (!remote && !local) || u.User != nil || strings.ContainsAny(base, "?#") {
		return fmt.Errorf("screen: 제안 주소 %q: 쿼리, 조각, 사용자 정보가 없는 https 주소나 http://127.0.0.1만 허용", u.Redacted())
	}
	return nil
}

type view struct {
	Page
	ProposalURL string
}

type handler struct {
	loader             Loader
	host, proposalBase string
	csp                string
}

// Handler는 host로 온 GET, HEAD만 받는다. proposalBase가 비면 링크 대신 명령을 보인다.
func Handler(l Loader, host, proposalBase string) (http.Handler, error) {
	if proposalBase != "" {
		if err := checkProposalBase(proposalBase); err != nil {
			return nil, err
		}
	}
	return &handler{loader: l, host: host, proposalBase: proposalBase, csp: contentSecurityPolicy()}, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Content-Security-Policy", h.csp)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Cache-Control", "no-store")

	// 다른 이름으로 루프백에 접근하는 DNS 재바인딩을 막는다.
	if r.Host != h.host {
		http.Error(w, "허용하지 않는 Host", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		header.Set("Allow", "GET, HEAD")
		http.Error(w, "읽기만 가능", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/" {
		page, err := h.loader.List(r.Context())
		h.render(w, "list.html", view{Page: page}, err)
		return
	}
	fp, ok := strings.CutPrefix(r.URL.Path, "/candidate/")
	if !ok || fp == "" || strings.Contains(fp, "/") {
		http.NotFound(w, r)
		return
	}
	page, err := h.loader.Detail(r.Context(), fp)
	v := view{Page: page}
	if h.proposalBase != "" {
		v.ProposalURL = h.proposalBase + "?candidate=" + url.QueryEscape(fp)
	}
	h.render(w, "detail.html", v, err)
}

// render는 다 만든 뒤에 쓴다. 오류 응답에는 고정 문구만 낸다.
func (h *handler) render(w http.ResponseWriter, name string, v view, err error) {
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "없는 후보", http.StatusNotFound)
		return
	}
	var buf bytes.Buffer
	if err == nil {
		if err = templates.ExecuteTemplate(&buf, name, v); err != nil {
			log.Printf("screen: %s: %v", name, err)
		}
	}
	if err != nil {
		http.Error(w, "화면을 만들지 못함. 서버의 stderr를 확인", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := w.Write(buf.Bytes()); err != nil {
		log.Printf("screen: 응답 쓰기: %v", err)
	}
}
