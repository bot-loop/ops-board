package blockreport

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
)

var (
	weekFrom = time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	weekTo   = time.Date(2027, 1, 3, 15, 0, 0, 0, time.UTC)
	asOf     = time.Date(2027, 1, 4, 0, 30, 0, 0, time.UTC)
	observed = time.Date(2027, 1, 4, 0, 20, 0, 0, time.UTC)
)

func input(records Records) Input {
	return Input{From: weekFrom, To: weekTo, Now: asOf, ExpiryGrace: 15 * time.Minute, Records: records}
}

func build(t *testing.T, in Input) Report {
	t.Helper()
	r, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBlockReportGolden(t *testing.T) {
	in := input(fixture(t))
	in.Proposed = []alert.BlockProposal{
		{ID: strings.Repeat("a", 64), Gateway: "local-envoy"},
		{ID: strings.Repeat("9", 64), Gateway: "local-envoy"},
	}
	got, err := json.MarshalIndent(build(t, in), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/report.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("got\n%s", got)
	}
}

func TestOverdue(t *testing.T) {
	after := func(d time.Duration) *time.Time { at := observed.Add(-d); return &at }
	for name, c := range map[string]struct {
		expires *time.Time
		reason  string // 빈 문자열이면 목록에 없음
	}{
		"expired":      {after(15*time.Minute + time.Second), reasonExpired},
		"at_grace":     {after(15 * time.Minute), ""},
		"within_grace": {after(time.Minute), ""},
		"not_yet":      {after(-time.Hour), ""},
		"no_expiry":    {nil, reasonNoExpiry},
	} {
		t.Run(name, func(t *testing.T) {
			got := build(t, input(Records{AsOf: asOf, Gateways: []Gateway{{Name: "edge", ObservedAt: observed,
				Rules: []Rule{{CIDR: netip.MustParsePrefix("203.0.113.7/32"), ExpiresAt: c.expires}}}}})).Overdue
			if c.reason == "" {
				if len(got) != 0 {
					t.Fatalf("%+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Reason != c.reason || (got[0].ExpiresAt == nil) != (c.expires == nil) ||
				(got[0].OverdueSeconds == nil) != (c.expires == nil) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestExecution(t *testing.T) {
	yes, no := true, false
	inside := weekFrom.Add(time.Hour)
	for name, c := range map[string]struct {
		e    Execution
		want Outcomes
	}{
		"applied":                     {Execution{inside, resultApplied, &yes}, Outcomes{Applied: 1}},
		"readback_unknown":            {Execution{inside, resultApplied, nil}, Outcomes{ReadbackUnknown: 1}},
		"applied_but_readback_false":  {Execution{inside, resultApplied, &no}, Outcomes{ReadbackFailed: 1}},
		"failed_and_readback_false":   {Execution{inside, resultFailed, &no}, Outcomes{ReadbackFailed: 1}},
		"failed_and_readback_unknown": {Execution{inside, resultFailed, nil}, Outcomes{ApplyFailed: 1}},
		"at_week_start":               {Execution{weekFrom, resultApplied, &yes}, Outcomes{Applied: 1}},
		"at_week_end":                 {Execution{weekTo, resultApplied, &yes}, Outcomes{}},
		"before_week":                 {Execution{weekFrom.Add(-time.Second), resultApplied, &yes}, Outcomes{}},
	} {
		t.Run(name, func(t *testing.T) {
			got := build(t, input(Records{AsOf: asOf, Proposals: []Proposal{{Execution: &c.e}}})).Execution
			if got != c.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestApproval(t *testing.T) {
	inside := weekFrom.Add(time.Hour)
	at := func(submitted time.Time, minutes ...int) Proposal {
		p := Proposal{SubmittedAt: submitted}
		for _, m := range minutes {
			p.ApprovedAt = append(p.ApprovedAt, submitted.Add(time.Duration(m)*time.Minute))
		}
		return p
	}
	for name, c := range map[string]struct {
		p                    Proposal
		asOf                 time.Time
		approved, unapproved int
	}{
		"two_approvals":              {at(inside, 1, 2), asOf, 1, 0},
		"one_approval_is_unapproved": {at(inside, 1), asOf, 0, 1},
		"no_approval":                {at(inside), asOf, 0, 1},
		"still_waiting":              {at(weekTo.Add(-time.Minute)), weekTo.Add(29 * time.Minute), 0, 0},
		"past_validity":              {at(weekTo.Add(-time.Minute)), weekTo.Add(29*time.Minute + time.Second), 0, 1},
		"second_approval_next_week":  {at(weekTo.Add(-time.Minute), 0, 2), asOf, 0, 0},
		"second_approval_this_week":  {at(weekFrom.Add(-time.Minute), 0, 2), asOf, 1, 0},
		"submitted_last_week":        {at(weekFrom.Add(-time.Hour), 1), asOf, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			in := input(Records{AsOf: c.asOf, Proposals: []Proposal{c.p}})
			got := build(t, in).Approval
			if got.Approved != c.approved || got.Unapproved != c.unapproved {
				t.Fatalf("got %+v", got)
			}
		})
	}
	t.Run("none_is_null", func(t *testing.T) {
		body, err := json.Marshal(build(t, input(Records{AsOf: asOf})))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"p50_seconds":null`, `"max_seconds":null`, `"missing_in_records":[]`, `"overdue":[]`} {
			if !strings.Contains(string(body), want) {
				t.Fatalf("%s 없음: %s", want, body)
			}
		}
	})
}

func TestBuildRejects(t *testing.T) {
	gateway := func(at time.Time) []Gateway { return []Gateway{{Name: "edge", ObservedAt: at}} }
	proposed := []alert.BlockProposal{{Gateway: "local-envoy"}}
	for name, in := range map[string]Input{
		// 게이트웨이가 없어 as_of 검사만 걸린다.
		"stale_as_of":         input(Records{AsOf: weekTo.Add(-time.Second)}),
		"future_as_of":        input(Records{AsOf: asOf.Add(time.Second)}),
		"stale_gateway":       input(Records{AsOf: asOf, Gateways: gateway(weekTo.Add(-time.Second))}),
		"gateway_after_as_of": input(Records{AsOf: asOf, Gateways: gateway(asOf.Add(time.Second))}),
		"gateway_not_read": {From: weekFrom, To: weekTo, Now: asOf, Proposed: proposed,
			Records: Records{AsOf: asOf, Gateways: gateway(observed)}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Build(in); !errors.Is(err, ErrBadRecords) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	// 경계값은 받는다.
	build(t, input(Records{AsOf: weekTo, Gateways: gateway(weekTo)}))
}
