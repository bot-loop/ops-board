package proposal

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/block"
	"github.com/bot-loop/ops-board/rules"
)

// block_ip 액션 정의의 버전이다. testdata의 사본과 테스트가 대조한다.
const (
	ActionBlock        = "block_ip"
	ActionBlockVersion = "ab81c8a3d1eec975" // ontology 커밋 bad483e의 파일 SHA-256 앞 16자
)

var evidenceForm = regexp.MustCompile(`^alert:[0-9a-f]{64}$`)

// BlockParams는 block_ip의 파라미터다. 필드 순서는 액션 정의와 같다.
type BlockParams struct {
	CIDR     string `json:"cidr"`
	TTL      int64  `json:"ttl"` // 초
	Gateway  string `json:"gateway"`
	Evidence string `json:"evidence"` // alert:<지문>
}

// BlockRequest는 차단 제안 하나를 만드는 값이다.
type BlockRequest struct {
	Prefix     netip.Prefix
	TTL        time.Duration
	Gateway    string
	Alert      alert.Occurrence
	Seq        int // 같은 게이트웨이와 대역의 몇 번째 제안인지. 1부터
	Reason     string
	NeverBlock []netip.Prefix // trusted_proxies를 합친 것
}

// NewBlock은 만료가 있는 block_ip 제안이다. 만료 시각은 실행기가 적용 시각에 ttl을 더해 정한다.
func NewBlock(r BlockRequest, now time.Time) (Document, error) {
	p := BlockParams{CIDR: r.Prefix.String(), TTL: int64(r.TTL / time.Second), Gateway: r.Gateway,
		Evidence: "alert:" + r.Alert.Fingerprint}
	if err := CheckBlock(p, r.NeverBlock); err != nil {
		return Document{}, err
	}
	// 대역만 쓰면 같은 날 다시 온 공격이 앞 문서와 같은 ID가 되어 Outbox가 버린다.
	target := strings.Join([]string{p.Gateway, p.CIDR, strconv.Itoa(r.Seq)}, "\x00")
	d := newDocument(ActionBlock, ActionBlockVersion, target, now)
	d.Params, d.Reason = p, r.Reason
	d.EvidenceRefs = []string{fmt.Sprintf("alert:%s/%d", r.Alert.Fingerprint, r.Alert.Number)}
	return d, nil
}

// CheckBlock은 만료가 없거나 넓거나 차단하면 안 되는 대역의 파라미터를 거부한다.
func CheckBlock(p BlockParams, neverBlock []netip.Prefix) error {
	reject := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrRejected}, args...)...)
	}
	if p.TTL <= 0 || p.TTL > int64(block.MaxTTL/time.Second) {
		return reject("ttl은 1~%d초: %d", int64(block.MaxTTL/time.Second), p.TTL)
	}
	prefix, err := netip.ParsePrefix(p.CIDR)
	if err != nil || prefix.String() != p.CIDR {
		return reject("정규형 cidr이 아님: %q", p.CIDR)
	}
	if err := block.CheckTarget(prefix); err != nil {
		return reject("%w", err)
	}
	if block.Overlaps(neverBlock, prefix) {
		return reject("차단 금지 대역과 겹침: %s", p.CIDR)
	}
	if !rules.GatewayName.MatchString(p.Gateway) {
		return reject("gateway %q", p.Gateway)
	}
	if !evidenceForm.MatchString(p.Evidence) {
		return reject("evidence %q", p.Evidence)
	}
	return nil
}
