package sketch

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestMergedRanges(t *testing.T) {
	s := open(t, DefaultConfig())
	at := func(offset, ms int, route string) span {
		sp := get("api", route)
		sp.end, sp.dur = sp.end.Add(time.Duration(offset)*time.Hour), time.Duration(ms)*time.Millisecond
		return sp
	}
	ingestAt(t, s, doc(at(-6, 100, "/a"), at(-4, 200, "/a"), at(-4, 200, "/a"), at(-2, 900, "/a"), at(-2, 50, "/b")), now)
	span := func(from, to int) Range {
		return Range{From: hour.Add(time.Duration(from) * time.Hour), To: hour.Add(time.Duration(to) * time.Hour)}
	}

	// 가운데 구간(-4시)은 빼고 두 구간을 병합한다. 라우트 순서로 나온다.
	got, err := s.MergedRanges(t.Context(), []Range{span(-6, -5), span(-2, -1)})
	if err != nil {
		t.Fatal(err)
	}
	if routes(got) != "api/a api/b" || got[0].Requests != 2 || got[0].Hours != 2 {
		t.Fatalf("%+v", got)
	}
	within(t, got[0].P99, 100)

	whole, err := s.Merged(t.Context(), span(-6, -1).From, span(-6, -1).To)
	if err != nil {
		t.Fatal(err)
	}
	joined, err := s.MergedRanges(t.Context(), []Range{span(-6, -3), span(-3, -1)})
	if err != nil || !reflect.DeepEqual(whole, joined) {
		t.Fatalf("%+v != %+v, %v", joined, whole, err)
	}
	if got, err := s.MergedRanges(t.Context(), nil); err != nil || got != nil {
		t.Fatal(got, err)
	}
	for name, ranges := range map[string][]Range{
		"overlap":  {span(-6, -3), span(-4, -1)},
		"unsorted": {span(-2, -1), span(-6, -5)},
		"empty":    {span(-6, -6)},
		"off_hour": {{From: hour.Add(time.Minute), To: hour.Add(time.Hour)}},
	} {
		if _, err := s.MergedRanges(t.Context(), ranges); !errors.Is(err, ErrBadRange) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
