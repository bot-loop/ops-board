package alert

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func blockProposal(id string, seq int, offset time.Duration) BlockProposal {
	return BlockProposal{Gateway: "gw", CIDR: "203.0.113.7/32", Seq: seq, ID: strings.Repeat(id, 64),
		Fingerprint: "f", Number: 1, TTL: time.Hour, At: at.Add(offset)}
}

func TestBlockProposals(t *testing.T) {
	s := open(t)
	first, second := blockProposal("b", 1, 0), blockProposal("a", 2, time.Minute)
	other := blockProposal("c", 1, 0)
	other.CIDR = "203.0.113.8/32"
	for _, p := range []BlockProposal{second, first, other} {
		if err := s.MarkBlockProposed(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	// 같은 ID는 그대로 둔다.
	again := first
	again.At = at.Add(time.Hour)
	if err := s.MarkBlockProposed(t.Context(), again); err != nil {
		t.Fatal(err)
	}
	// 다른 ID가 같은 Seq면 오류다.
	if err := s.MarkBlockProposed(t.Context(), blockProposal("d", 1, 0)); err == nil {
		t.Error("같은 Seq를 받음")
	}
	if n, err := s.BlockProposalCount(t.Context(), "gw", "203.0.113.7/32"); err != nil || n != 2 {
		t.Errorf("%d %v", n, err)
	}
	got, err := s.BlockProposals(t.Context(), at, at.Add(time.Minute))
	if err != nil || !slices.Equal(got, []BlockProposal{first, other}) {
		t.Errorf("%+v %v", got, err)
	}
	got, err = s.BlockProposals(t.Context(), at.Add(time.Second), at.Add(time.Hour))
	if err != nil || !slices.Equal(got, []BlockProposal{second}) {
		t.Errorf("%+v %v", got, err)
	}
}

func TestMarkBlockProposedRejectsNoTTL(t *testing.T) {
	s := open(t)
	for name, ttl := range map[string]time.Duration{"none": 0, "negative": -time.Hour, "over_one_day": 25 * time.Hour} {
		p := blockProposal("a", 1, 0)
		p.TTL = ttl
		if err := s.MarkBlockProposed(t.Context(), p); err == nil {
			t.Errorf("%s: 받음", name)
		}
	}
	if n, err := s.BlockProposalCount(t.Context(), "gw", "203.0.113.7/32"); err != nil || n != 0 {
		t.Errorf("%d %v", n, err)
	}
}
