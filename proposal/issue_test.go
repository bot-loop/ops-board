package proposal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bot-loop/ops-board/candidate"
	"github.com/bot-loop/ops-board/evidence"
	"github.com/bot-loop/ops-board/rules"
	"github.com/bot-loop/ops-board/sketch"
)

var update = flag.Bool("update", false, "골든 파일을 다시 씀")

var issueTarget = rules.IssueTarget{Service: "demo-shop", Tracker: "github", Container: "bot-loop/ops-board",
	Labels: []string{"performance"}}

func slowRecord() candidate.Record {
	key := sketch.Key{Service: "demo-shop", Method: "GET", Route: "/orders/{id}"}
	return candidate.Record{Fingerprint: candidate.Fingerprint("slow-p50", key), Key: key, RuleID: "slow-p50",
		State: candidate.StateOpen, LevelMS: 500, SlowDays: 9, FirstSeenOn: "2026-12-01", LastSeenOn: "2026-12-21", ReturnCount: 1}
}

func logRecord() candidate.Record {
	c := slowRecord()
	c.Kind, c.RuleID, c.LevelMS, c.SlowDays = candidate.KindLogError, "silent-error", 0, 0
	c.Scope, c.Template, c.LogCount, c.LogDays = "app.orders", "결제 <num> 실패", 12, 3
	c.CodeRepo, c.CodeRef = "demo-shop", "orders/pay.go:42"
	return c
}

func samples() evidence.Evidence {
	return evidence.Evidence{Status: evidence.StatusOK, Samples: []evidence.Sample{{
		TraceID: "0af7651916cd43dd8448eb211c80319c", Date: "2026-12-21", DurationMS: 612.5, Partial: true,
		TopSpans:   []evidence.TopSpan{{Service: "orders", Name: "GET /stock/{id}", Peer: "inventory", Spans: 6, SelfMS: 372.9}},
		Sequential: []evidence.Repetition{{Service: "orders", Name: "GET /stock/{id}", Calls: 6, TotalMS: 372.9, OnCriticalPath: true}},
	}}}
}

func newIssue(t *testing.T, c candidate.Record, ev evidence.Evidence) (Document, string) {
	t.Helper()
	d, err := NewIssue(c, issueTarget, ev, "person:picker", "이유", now)
	if err != nil {
		t.Fatal(err)
	}
	return d, string(d.Attachments[0].Bytes)
}

func TestProposeIssueGolden(t *testing.T) {
	d, body := newIssue(t, slowRecord(), samples())
	got, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/issue.golden.md"
	if *update {
		if err := os.WriteFile(golden, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wantBody, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if body != string(wantBody) {
		t.Errorf("본문:\n%s", body)
	}
	fp := slowRecord().Fingerprint
	id := sha256.Sum256([]byte("create_issue\x006aa4853a8d67f1db\x00" + fp + "\x002026-12-22"))
	sum := sha256.Sum256(wantBody)
	size, err := json.Marshal(len(wantBody))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"schema":"ops-board.action_proposal.v1","id":"` + hex.EncodeToString(id[:]) + `","action_type":"create_issue",` +
		`"action_type_version":"6aa4853a8d67f1db","requested_by":"bot:ops-board","on_behalf_of":"person:picker",` +
		`"params":{"tracker":"github","container":"bot-loop/ops-board","title":"[성능] GET /orders/{id} p50 500ms 이상 지연 개선",` +
		`"body":"body.md","labels":["performance"],"dedupe_key":"` + fp + `","evidence":"endpoint:demo-shop/GET /orders/{id}"},` +
		`"reason":"이유","evidence_refs":["endpoint:demo-shop/GET /orders/{id}"],` +
		`"attachments":[{"name":"body.md","sha256":"` + hex.EncodeToString(sum[:]) + `","size":` + string(size) + `}],` +
		`"created_at":"2026-12-22T09:30:00Z"}`
	if string(got) != want {
		t.Errorf("%s", got)
	}
}

func TestIssueAttachmentHash(t *testing.T) {
	d, body := newIssue(t, slowRecord(), samples())
	a := d.Attachments[0]
	if sum := sha256.Sum256([]byte(body)); a.SHA256 != hex.EncodeToString(sum[:]) || a.Size != len(body) || a.Name != "body.md" {
		t.Errorf("%+v", a)
	}
}

func TestIssueLogCandidate(t *testing.T) {
	d, body := newIssue(t, logRecord(), evidence.Evidence{})
	p := d.Params.(IssueParams)
	if p.Title != "[오류] demo-shop 결제 <num> 실패 확인" || p.Evidence != "endpoint:demo-shop/GET /orders/{id}" {
		t.Errorf("%+v", p)
	}
	for _, want := range []string{"- 로그 템플릿: `결제 <num> 실패`\n", "- scope: `app.orders`\n", "- 오류 로그: 12건, 3일\n",
		"- 코드 위치: `demo-shop` `orders/pay.go:42`\n", "- 같은 템플릿의 오류 로그가 다시 나오지 않음\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("%q 없음:\n%s", want, body)
		}
	}
	c := logRecord()
	c.Scope, c.CodeRepo, c.CodeRef = "", "", ""
	if _, body := newIssue(t, c, evidence.Evidence{}); !strings.Contains(body, "- scope: -\n") ||
		!strings.Contains(body, "- 코드 위치: 찾지 못함\n") {
		t.Errorf("%s", body)
	}
}

func TestNewIssueRejects(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*candidate.Record)
		want   error
	}{
		"suppressed": {func(c *candidate.Record) { c.State = candidate.StateSuppressed }, ErrNotOpen},
		"no_method":  {func(c *candidate.Record) { c.Method = "" }, ErrNoEvidence},
		"no_route":   {func(c *candidate.Record) { c.Route = "" }, ErrNoEvidence},
		"huge_body":  {func(c *candidate.Record) { c.Route = "/" + strings.Repeat("a", maxBodyBytes) }, ErrRejected},
	} {
		t.Run(name, func(t *testing.T) {
			r := slowRecord()
			c.change(&r)
			if _, err := NewIssue(r, issueTarget, samples(), "person:picker", "이유", now); !errors.Is(err, c.want) {
				t.Errorf("%v", err)
			}
		})
	}
}

// 밖에서 온 값은 코드 스팬 안에만 있어야 한다.
func TestIssueBodyEscapes(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"backticks": {"a``b`c", "```a``b`c```"},
		"edge":      {"`x`", "`` `x` ``"},
		"spaces":    {" x ", "`  x  `"},
		"mention":   {"@someone #1", "`@someone #1`"},
		"newline":   {"a\n## 제목\r\n\u2028\u202eb", "`a?## 제목????b`"},
		"html":      {"<img src=x>[l](http://x)", "`<img src=x>[l](http://x)`"},
	} {
		t.Run(name, func(t *testing.T) {
			r := logRecord()
			r.Template = c.in
			_, body := newIssue(t, r, evidence.Evidence{})
			if !strings.Contains(body, "- 로그 템플릿: "+c.want+"\n") {
				t.Errorf("%s", body)
			}
			// 표본의 문자열도 같은 방식으로 감싼다.
			ev := evidence.Evidence{Status: evidence.StatusOK, Samples: []evidence.Sample{{TraceID: c.in, Date: c.in,
				TopSpans: []evidence.TopSpan{{Service: c.in, Name: c.in, Peer: c.in}}}}}
			_, body = newIssue(t, slowRecord(), ev)
			if want := "- 표본 trace " + c.want + ": " + c.want + ", 0ms\n  - 임계 경로: " + c.want + " " + c.want + " → " + c.want +
				", span 0개"; !strings.Contains(body, want) {
				t.Errorf("%s", body)
			}
		})
	}
}

func TestIssueTitleLimit(t *testing.T) {
	for name, char := range map[string]string{"hangul_120": "가", "four_bytes": "𠀀"} {
		t.Run(name, func(t *testing.T) {
			r := logRecord()
			r.Service, r.Template = strings.Repeat(char, 300), strings.Repeat(char, 300)
			d, _ := newIssue(t, r, evidence.Evidence{})
			got := d.Params.(IssueParams).Title
			if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 120 || len(got) > 480 {
				t.Errorf("%d자 %d바이트", utf8.RuneCountInString(got), len(got))
			}
		})
	}
}

func TestIssueBodyLimit(t *testing.T) {
	ev := evidence.Evidence{Status: evidence.StatusOK}
	for _, id := range []string{"first", "second", "third"} {
		ev.Samples = append(ev.Samples, evidence.Sample{TraceID: id,
			TopSpans: []evidence.TopSpan{{Name: strings.Repeat("n", 30000)}}})
	}
	d, body := newIssue(t, slowRecord(), ev)
	if len(body) > 65536 || d.Attachments[0].Size != len(body) || !strings.Contains(body, "`first`") ||
		!strings.Contains(body, "`second`") || strings.Contains(body, "`third`") ||
		!strings.Contains(body, "- 길이 상한으로 뺀 표본: 1개\n") || !strings.Contains(body, "## 후보 지문") {
		t.Errorf("%d바이트", len(body))
	}
}

// 제목에는 코드 스팬이 없어 줄바꿈과 방향 제어 문자를 바꿔 한 줄로 만든다.
func TestIssueTitleIsOneLine(t *testing.T) {
	r := logRecord()
	r.Template = "a\r\n## b\u2028\u202ec"
	d, _ := newIssue(t, r, evidence.Evidence{})
	if got := d.Params.(IssueParams).Title; got != "[오류] demo-shop a??## b??c 확인" {
		t.Errorf("%q", got)
	}
}
