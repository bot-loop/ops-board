package alert

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestVoteKeepsLastValueAndEvents(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Ticket)
	fp := Fingerprint("slo-burn", "demo-shop-latency")
	for i, value := range []string{VoteNeeded, VoteNotNeeded} {
		o, err := s.Vote(t.Context(), Vote{fp, 1, "person:a", value}, at.Add(time.Duration(i)*time.Hour))
		if err != nil || !o.FiredAt.Equal(at) || o.Number != 1 {
			t.Fatalf("%+v %v", o, err)
		}
	}
	got, err := s.Votes(t.Context())
	if err != nil || !slices.Equal(got, []Vote{{fp, 1, "person:a", VoteNotNeeded}}) {
		t.Errorf("%+v %v", got, err)
	}
	var events int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM vote_event").Scan(&events); err != nil || events != 2 {
		t.Errorf("%d %v", events, err)
	}
}

func TestVoteRejects(t *testing.T) {
	s := open(t)
	observeAt(t, s, 0, Firing, Ticket)
	fp := Fingerprint("slo-burn", "demo-shop-latency")
	for name, v := range map[string]Vote{
		"fingerprint": {Fingerprint("a", "b"), 1, "person:a", VoteNeeded},
		"number":      {fp, 2, "person:a", VoteNeeded},
	} {
		if _, err := s.Vote(t.Context(), v, at); !errors.Is(err, ErrNoOccurrence) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Vote(t.Context(), Vote{fp, 1, "person:a", "maybe"}, at); err == nil {
		t.Error("모르는 값을 저장함")
	}
	if got, err := s.Votes(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestLastProposed(t *testing.T) {
	s := open(t)
	for _, day := range []string{"2026-12-22", "2026-12-15", "2026-12-22"} {
		if err := s.MarkProposed(t.Context(), "fp", day, "id-"+day); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LastProposed(t.Context())
	if err != nil || len(got) != 1 || got["fp"] != "2026-12-22" {
		t.Errorf("%v %v", got, err)
	}
}
