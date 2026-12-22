package rules

// 차단 탐지 판정이다. 계약은 docs/design/v0.3.md의 #15 절에 있다.

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/bot-loop/ops-board/block"
)

const blockSchema = "ops-board.block_rule.v1"

const (
	minBlockWindow = time.Minute
	maxBlockWindow = 15 * time.Minute
	maxBlockGrace  = 5 * time.Minute
	minBlockTTL    = 5 * time.Minute
	maxCooldown    = 7 * day
	minCheckCount  = 10
)

// 제외 사유다.
const (
	ExcludeProtected    = "protected"
	ExcludeTrustedProxy = "trusted_proxy"
	ExcludeNeverBlock   = "never_block"
)

// GatewayName은 ontology config.gateways의 이름 형식이다.
var GatewayName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// BlockCheck는 검사 하나다.
type BlockCheck struct {
	ID, Path      string
	MinRequests   int64
	MinErrorRatio float64 // 0이면 오류 비율을 보지 않음
}

// Block은 차단 탐지 규칙이다. LoadBlock으로만 만든다.
type Block struct {
	ID, Version, Severity              string
	Window, Grace                      time.Duration
	Chain                              block.Chain
	IPv4Prefix, IPv6Prefix, MaxClients int
	Checks                             []BlockCheck
	MaxTargets                         int
	NeverBlock                         []netip.Prefix
	Gateway                            string
	TTL, Cooldown                      time.Duration
	MaxPerDay                          int
}

// BlockTarget은 검사에 걸린 대역 하나다.
type BlockTarget struct {
	Prefix  netip.Prefix
	Check   string // BlockCheck.ID
	Count   block.Count
	Exclude string // 빈 문자열이면 제안 대상
}

type blockFile struct {
	Schema   string        `yaml:"schema"`
	ID       string        `yaml:"id"`
	Severity string        `yaml:"severity"`
	Window   time.Duration `yaml:"window"`
	Grace    time.Duration `yaml:"grace"`
	Client   struct {
		// 빠뜨린 값이 0이나 false로 읽히지 않게 포인터로 받는다.
		TrustedHops *int  `yaml:"trusted_hops"`
		PeerInXFF   *bool `yaml:"peer_in_xff"`
		// []string은 null 항목을 조용히 버린다.
		TrustedProxies []*string `yaml:"trusted_proxies"`
		IPv4Prefix     int       `yaml:"ipv4_prefix"`
		IPv6Prefix     int       `yaml:"ipv6_prefix"`
		MaxClients     int       `yaml:"max_clients"`
	} `yaml:"client"`
	Checks []struct {
		ID            string   `yaml:"id"`
		Path          string   `yaml:"path"`
		MinRequests   int64    `yaml:"min_requests"`
		MinErrorRatio *float64 `yaml:"min_error_ratio"`
	} `yaml:"checks"`
	MaxTargets int       `yaml:"max_targets"`
	NeverBlock []*string `yaml:"never_block"`
	Proposal   struct {
		Gateway   string        `yaml:"gateway"`
		TTL       time.Duration `yaml:"ttl"`
		Cooldown  time.Duration `yaml:"cooldown"`
		MaxPerDay int           `yaml:"max_per_day"`
	} `yaml:"proposal"`
}

// LoadBlock은 YAML 문서 하나를 읽는다. 모르는 필드와 범위 밖 값은 ErrBadRule이다.
func LoadBlock(r io.Reader) (Block, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Block{}, fmt.Errorf("rules: 규칙 파일 읽기: %w", err)
	}
	var f blockFile
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Block{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	if f.Schema != blockSchema {
		return Block{}, fmt.Errorf("%w: schema %q", ErrBadRule, f.Schema)
	}
	b, err := f.build()
	if err != nil {
		return Block{}, fmt.Errorf("%w: %w", ErrBadRule, err)
	}
	sum := sha256.Sum256(data)
	b.Version = hex.EncodeToString(sum[:8])
	return b, nil
}

// build의 오류 문구는 필드 이름으로 시작한다.
func (f blockFile) build() (Block, error) {
	c, p := f.Client, f.Proposal
	b := Block{ID: f.ID, Severity: f.Severity, Window: f.Window, Grace: f.Grace,
		IPv4Prefix: c.IPv4Prefix, IPv6Prefix: c.IPv6Prefix, MaxClients: c.MaxClients, MaxTargets: f.MaxTargets,
		Gateway: p.Gateway, TTL: p.TTL, Cooldown: p.Cooldown, MaxPerDay: p.MaxPerDay}
	if !ruleID.MatchString(f.ID) {
		return b, fmt.Errorf("id %q", f.ID)
	}
	if f.Severity != "ticket" && f.Severity != "page" {
		return b, fmt.Errorf("severity %q", f.Severity)
	}
	if f.Window < minBlockWindow || f.Window > maxBlockWindow || f.Window%time.Minute != 0 {
		return b, fmt.Errorf("window는 %s~%s, 1분 단위: %s", minBlockWindow, maxBlockWindow, f.Window)
	}
	if f.Grace < 0 || f.Grace > maxBlockGrace {
		return b, fmt.Errorf("grace는 0s~%s: %s", maxBlockGrace, f.Grace)
	}
	if c.TrustedHops == nil {
		return b, fmt.Errorf("client.trusted_hops가 없음")
	}
	if c.PeerInXFF == nil {
		return b, fmt.Errorf("client.peer_in_xff가 없음")
	}
	proxies, err := parsePrefixes("client.trusted_proxies", c.TrustedProxies)
	if err != nil {
		return b, err
	}
	b.Chain = block.Chain{TrustedHops: *c.TrustedHops, PeerInXFF: *c.PeerInXFF, Proxies: proxies}
	if err := b.Chain.Validate(); err != nil {
		return b, fmt.Errorf("client: %w", err)
	}
	if c.IPv4Prefix < block.MinBitsV4 || c.IPv4Prefix > 32 {
		return b, fmt.Errorf("client.ipv4_prefix는 %d~32: %d", block.MinBitsV4, c.IPv4Prefix)
	}
	if c.IPv6Prefix < block.MinBitsV6 || c.IPv6Prefix > 64 {
		return b, fmt.Errorf("client.ipv6_prefix는 %d~64: %d", block.MinBitsV6, c.IPv6Prefix)
	}
	if c.MaxClients < 1000 || c.MaxClients > 1_000_000 {
		return b, fmt.Errorf("client.max_clients는 1000~1000000: %d", c.MaxClients)
	}
	if n := len(f.Checks); n < 1 || n > 10 {
		return b, fmt.Errorf("checks는 1~10개: %d", n)
	}
	for _, check := range f.Checks {
		if !ruleID.MatchString(check.ID) || slices.ContainsFunc(b.Checks, func(o BlockCheck) bool { return o.ID == check.ID }) {
			return b, fmt.Errorf("checks의 id %q: 형식이 다르거나 중복", check.ID)
		}
		if !strings.HasPrefix(check.Path, "/") || path.Clean(check.Path) != check.Path {
			return b, fmt.Errorf("checks.path %q: /로 시작하는 정리한 경로여야 함", check.Path)
		}
		if check.MinRequests < minCheckCount {
			return b, fmt.Errorf("checks.min_requests는 %d 이상: %d", minCheckCount, check.MinRequests)
		}
		out := BlockCheck{ID: check.ID, Path: check.Path, MinRequests: check.MinRequests}
		if r := check.MinErrorRatio; r != nil {
			// NaN도 거부하도록 범위 안인지를 묻는다.
			if !(*r > 0 && *r <= 1) {
				return b, fmt.Errorf("checks.min_error_ratio는 0 초과 1 이하: %v", *r)
			}
			out.MinErrorRatio = *r
		}
		b.Checks = append(b.Checks, out)
	}
	if f.MaxTargets < 1 || f.MaxTargets > 100 {
		return b, fmt.Errorf("max_targets는 1~100: %d", f.MaxTargets)
	}
	if n := len(f.NeverBlock); n < 1 || n > 1000 {
		return b, fmt.Errorf("never_block은 1~1000개: %d", n)
	}
	if b.NeverBlock, err = parsePrefixes("never_block", f.NeverBlock); err != nil {
		return b, err
	}
	if !GatewayName.MatchString(p.Gateway) {
		return b, fmt.Errorf("proposal.gateway %q", p.Gateway)
	}
	if p.TTL < minBlockTTL || p.TTL > block.MaxTTL || p.TTL%time.Second != 0 {
		return b, fmt.Errorf("proposal.ttl은 %s~%s, 1초 단위: %s", minBlockTTL, block.MaxTTL, p.TTL)
	}
	// 앞 제안이 승인 기한 끝에 승인돼도 차단이 끝난 뒤에 다시 제안한다.
	if least := p.TTL + block.ApprovalValid; p.Cooldown < least || p.Cooldown > maxCooldown {
		return b, fmt.Errorf("proposal.cooldown은 %s~%s: %s", least, maxCooldown, p.Cooldown)
	}
	if p.MaxPerDay < 1 || p.MaxPerDay > block.MaxPerDay {
		return b, fmt.Errorf("proposal.max_per_day는 1~%d: %d", block.MaxPerDay, p.MaxPerDay)
	}
	return b, nil
}

func parsePrefixes(field string, values []*string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, v := range values {
		if v == nil {
			return nil, fmt.Errorf("%s에 빈 항목", field)
		}
		p, err := block.ParsePrefix(*v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// Range는 now에 판정할 창 [from, to)다. UTC 시각 기준이다.
func (b Block) Range(now time.Time) (from, to time.Time) {
	to = now.Add(-b.Grace).UTC().Truncate(time.Minute)
	return to.Add(-b.Window), to
}

// Judge는 검사에 걸린 대역을 요청이 많은 순, 같으면 주소 순으로 돌려준다.
// clients의 Counts는 b.Checks의 경로 순서다. 검사는 파일 순서대로 보고 먼저 맞는 것 하나다.
func (b Block) Judge(clients []block.Client) []BlockTarget {
	var out []BlockTarget
	for _, c := range clients {
		for i, check := range b.Checks {
			n := c.Counts[i]
			if n.Requests < check.MinRequests || float64(n.Errors) < check.MinErrorRatio*float64(n.Requests) {
				continue
			}
			out = append(out, BlockTarget{Prefix: c.Prefix, Check: check.ID, Count: n, Exclude: b.exclude(c.Prefix)})
			break
		}
	}
	slices.SortFunc(out, func(x, y BlockTarget) int {
		return cmp.Or(cmp.Compare(y.Count.Requests, x.Count.Requests), block.ComparePrefix(x.Prefix, y.Prefix))
	})
	return out
}

func (b Block) exclude(p netip.Prefix) string {
	switch {
	// 묶음은 정규형이고 폭이 허용 범위 안이라 CheckTarget이 거부하면 보호 대역이다.
	case block.CheckTarget(p) != nil:
		return ExcludeProtected
	case block.Overlaps(b.Chain.Proxies, p):
		return ExcludeTrustedProxy
	case block.Overlaps(b.NeverBlock, p):
		return ExcludeNeverBlock
	}
	return ""
}

// Reason은 제안의 이유 문장이다. 규칙의 값과 수만 들어간다.
func (b Block) Reason(t BlockTarget, from, to time.Time) string {
	return fmt.Sprintf("%s부터 %s, %s: 요청 %d, 4xx %d(%s@%s)",
		from.UTC().Format(time.RFC3339), to.Sub(from), t.Check, t.Count.Requests, t.Count.Errors, b.ID, b.Version)
}
