package proposal

import (
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/bot-loop/ops-board/alert"
)

const blockFingerprint = "583e29a3d9345f1002c85d8a667a762156f47dcacaf68ca662fecc40734c7ab3"

var (
	blockNow   = time.Date(2026, 12, 28, 1, 0, 30, 0, time.UTC)
	neverBlock = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
)

func blockRequest(seq int) BlockRequest {
	return BlockRequest{Prefix: netip.MustParsePrefix("203.0.113.7/32"), TTL: time.Hour, Gateway: "local-envoy",
		Alert: alert.Occurrence{Fingerprint: blockFingerprint, Number: 1}, Seq: seq, Reason: "이유", NeverBlock: neverBlock}
}

func TestNewBlockGolden(t *testing.T) {
	if got := alert.Fingerprint("block-abuse", "203.0.113.7/32"); got != blockFingerprint {
		t.Fatalf("지문 %s", got)
	}
	for name, c := range map[string]struct {
		seq int
		id  string
	}{
		"seq_1": {1, "d0d52513a52b790e04a58755e638bfac0f9c2d4f36e098cf09fb42a676a4041d"},
		"seq_2": {2, "d63a9fa264b57abd2fcd4082c4f62ef0f3f63f396560d781de4a1e00debb6e95"},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := NewBlock(blockRequest(c.seq), blockNow)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(d)
			want := `{"schema":"ops-board.action_proposal.v1","id":"` + c.id + `","action_type":"block_ip",` +
				`"action_type_version":"ab81c8a3d1eec975","requested_by":"bot:ops-board",` +
				`"params":{"cidr":"203.0.113.7/32","ttl":3600,"gateway":"local-envoy","evidence":"alert:` + blockFingerprint + `"},` +
				`"reason":"이유","evidence_refs":["alert:` + blockFingerprint + `/1"],"attachments":[],"created_at":"2026-12-28T01:00:30Z"}`
			if err != nil || string(got) != want {
				t.Errorf("%s %v", got, err)
			}
		})
	}
}

func TestCheckBlockRejects(t *testing.T) {
	good := BlockParams{CIDR: "203.0.113.7/32", TTL: 3600, Gateway: "local-envoy", Evidence: "alert:" + blockFingerprint}
	if err := CheckBlock(good, neverBlock); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*BlockParams){
		"no_ttl":        func(p *BlockParams) { p.TTL = 0 },
		"negative_ttl":  func(p *BlockParams) { p.TTL = -1 },
		"over_one_day":  func(p *BlockParams) { p.TTL = 86401 },
		"not_a_cidr":    func(p *BlockParams) { p.CIDR = "203.0.113.7" },
		"upper_case":    func(p *BlockParams) { p.CIDR = "2001:DB8::/64" },
		"host_bits":     func(p *BlockParams) { p.CIDR = "203.0.113.7/24" },
		"mapped":        func(p *BlockParams) { p.CIDR = "::ffff:203.0.113.7/128" },
		"too_wide_v4":   func(p *BlockParams) { p.CIDR = "203.0.112.0/23" },
		"too_wide_v6":   func(p *BlockParams) { p.CIDR = "2001:db8::/47" },
		"protected":     func(p *BlockParams) { p.CIDR = "10.0.0.1/32" },
		"never_block":   func(p *BlockParams) { p.CIDR = "192.0.2.10/32" },
		"gateway":       func(p *BlockParams) { p.Gateway = "a b" },
		"no_evidence":   func(p *BlockParams) { p.Evidence = "" },
		"bad_evidence":  func(p *BlockParams) { p.Evidence = "alert:abc" },
		"long_evidence": func(p *BlockParams) { p.Evidence += "0" },
	} {
		t.Run(name, func(t *testing.T) {
			p := good
			change(&p)
			if err := CheckBlock(p, neverBlock); !errors.Is(err, ErrRejected) {
				t.Errorf("%+v %v", p, err)
			}
		})
	}
	r := blockRequest(1)
	r.TTL = 0
	if d, err := NewBlock(r, blockNow); !errors.Is(err, ErrRejected) || d.ID != "" {
		t.Errorf("%+v %v", d, err)
	}
}
