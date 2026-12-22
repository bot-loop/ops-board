package blockreport

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/block"
)

// 만료 지난 규칙의 이유다.
const (
	reasonExpired  = "expired"
	reasonNoExpiry = "no_expiry"
)

// Input은 보고 한 번의 입력이다.
type Input struct {
	From, To, Now time.Time // 보고 주 [From, To)와 지금
	ExpiryGrace   time.Duration
	Proposed      []alert.BlockProposal // 그 주의 것
	Records       Records
}

// Report는 ops-board.block_report.v1에서 schema, week, rule을 뺀 것이다.
type Report struct {
	AsOf             string    `json:"as_of"`
	Proposed         int       `json:"proposed"`
	MissingInRecords []string  `json:"missing_in_records"` // 기록 파일에 없는 제안 ID
	Approval         Approval  `json:"approval"`
	Execution        Outcomes  `json:"execution"`
	WrongBlocks      int       `json:"wrong_blocks"`
	Overdue          []Overdue `json:"overdue"`
}

// Approval은 승인 수와 제출부터 두 번째 승인까지 걸린 시간이다.
type Approval struct {
	Approved   int    `json:"approved"`
	Unapproved int    `json:"unapproved"`
	P50Seconds *int64 `json:"p50_seconds"` // 승인이 없으면 null
	MaxSeconds *int64 `json:"max_seconds"`
}

// Outcomes는 실행 하나를 한 곳에만 센다.
type Outcomes struct {
	Applied         int `json:"applied"`
	ApplyFailed     int `json:"apply_failed"`
	ReadbackFailed  int `json:"readback_failed"`
	ReadbackUnknown int `json:"readback_unknown"`
}

// Overdue는 만료가 없거나 지났는데 게이트웨이에 남은 규칙이다.
type Overdue struct {
	Gateway        string  `json:"gateway"`
	CIDR           string  `json:"cidr"`
	Reason         string  `json:"reason"`
	ExpiresAt      *string `json:"expires_at"`
	OverdueSeconds *int64  `json:"overdue_seconds"` // observed_at - expires_at
}

// Build는 보고를 계산한다. 시각과 게이트웨이의 검사에 걸리면 ErrBadRecords다.
func Build(in Input) (Report, error) {
	if err := check(in); err != nil {
		return Report{}, fmt.Errorf("%w: %w", ErrBadRecords, err)
	}
	r := Report{AsOf: stamp(in.Records.AsOf), Proposed: len(in.Proposed), MissingInRecords: []string{},
		Overdue: overdue(in.Records.Gateways, in.ExpiryGrace)}
	recorded := map[string]bool{}
	for _, p := range in.Records.Proposals {
		recorded[p.ID] = true
		if e := p.Execution; e != nil && inWeek(in, e.StartedAt) {
			r.Execution.add(*e)
		}
		if at := p.WrongBlockAt; at != nil && inWeek(in, *at) {
			r.WrongBlocks++
		}
	}
	for _, p := range in.Proposed {
		if !recorded[p.ID] {
			r.MissingInRecords = append(r.MissingInRecords, p.ID)
		}
	}
	r.Approval = approval(in)
	return r, nil
}

// check는 보고 주의 끝까지 읽지 않은 기록을 0건으로 적지 않게 막는다.
func check(in Input) error {
	asOf := in.Records.AsOf
	if asOf.Before(in.To) {
		return fmt.Errorf("as_of %s가 보고 주의 끝보다 이름", stamp(asOf))
	}
	if asOf.After(in.Now) {
		return fmt.Errorf("as_of %s가 미래", stamp(asOf))
	}
	read := map[string]bool{}
	for _, g := range in.Records.Gateways {
		if g.ObservedAt.Before(in.To) || g.ObservedAt.After(asOf) {
			return fmt.Errorf("%s의 observed_at %s가 보고 주의 끝과 as_of 사이가 아님", g.Name, stamp(g.ObservedAt))
		}
		read[g.Name] = true
	}
	for _, p := range in.Proposed {
		if !read[p.Gateway] {
			return fmt.Errorf("보고 주의 제안이 쓴 게이트웨이 %s가 gateways에 없음", p.Gateway)
		}
	}
	return nil
}

func inWeek(in Input, t time.Time) bool { return !t.Before(in.From) && t.Before(in.To) }

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// approval의 승인은 두 번째 승인 시각의 주에, 미승인은 제출한 주에 센다.
func approval(in Input) (a Approval) {
	var waits []time.Duration
	for _, p := range in.Records.Proposals {
		if len(p.ApprovedAt) >= block.Approvals {
			if at := p.ApprovedAt[block.Approvals-1]; inWeek(in, at) {
				waits = append(waits, at.Sub(p.SubmittedAt))
			}
			continue
		}
		if inWeek(in, p.SubmittedAt) && p.SubmittedAt.Add(block.ApprovalValid).Before(in.Records.AsOf) {
			a.Unapproved++
		}
	}
	if n := len(waits); n > 0 {
		slices.Sort(waits)
		p50, longest := int64(waits[(n-1)/2]/time.Second), int64(waits[n-1]/time.Second)
		a.Approved, a.P50Seconds, a.MaxSeconds = n, &p50, &longest
	}
	return a
}

// add는 위에서부터 먼저 맞는 것 하나에 센다. 확인하지 않은 적용은 성공이 아니다.
func (o *Outcomes) add(e Execution) {
	switch {
	case e.ReadbackOK != nil && !*e.ReadbackOK:
		o.ReadbackFailed++
	case e.Result == resultFailed:
		o.ApplyFailed++
	case e.ReadbackOK == nil:
		o.ReadbackUnknown++
	default:
		o.Applied++
	}
}

// overdue는 주와 무관하게 게이트웨이에 남은 규칙을 게이트웨이, 대역 순으로 돌려준다.
func overdue(gateways []Gateway, grace time.Duration) []Overdue {
	type found struct {
		prefix netip.Prefix
		row    Overdue
	}
	var all []found
	for _, g := range gateways {
		for _, r := range g.Rules {
			row := Overdue{Gateway: g.Name, CIDR: r.CIDR.String(), Reason: reasonNoExpiry}
			if r.ExpiresAt != nil {
				late := g.ObservedAt.Sub(*r.ExpiresAt)
				if late <= grace {
					continue
				}
				at, seconds := stamp(*r.ExpiresAt), int64(late/time.Second)
				row.Reason, row.ExpiresAt, row.OverdueSeconds = reasonExpired, &at, &seconds
			}
			all = append(all, found{r.CIDR, row})
		}
	}
	slices.SortFunc(all, func(a, b found) int {
		// 같은 대역이 두 줄이면 UTC로 쓴 만료 시각 순. 만료 없는 것이 앞.
		return cmp.Or(cmp.Compare(a.row.Gateway, b.row.Gateway), block.ComparePrefix(a.prefix, b.prefix),
			cmp.Compare(deref(a.row.ExpiresAt), deref(b.row.ExpiresAt)))
	})
	out := make([]Overdue, 0, len(all))
	for _, f := range all {
		out = append(out, f.row)
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
