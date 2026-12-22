package sketch

import (
	"errors"
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestDayRangeAcrossDST(t *testing.T) {
	ny := zone(t, "America/New_York")
	from, to, err := DayRange(time.Date(2026, 11, 1, 12, 0, 0, 0, ny), ny)
	if err != nil || to.Sub(from) != 25*time.Hour || from.Location() != time.UTC {
		t.Fatal(from, to, err)
	}
	// 자정이 없는 날: 01시부터 23시간
	scl := zone(t, "America/Santiago")
	from, to, err = DayRange(time.Date(2026, 9, 6, 12, 0, 0, 0, scl), scl)
	if err != nil || from.In(scl).Day() != 6 || from.In(scl).Hour() != 1 || to.Sub(from) != 23*time.Hour {
		t.Fatal(from.In(scl), to.In(scl), err)
	}
	if _, _, err := DayRange(now, zone(t, "Asia/Kolkata")); !errors.Is(err, ErrBadRange) {
		t.Fatal(err)
	}
}

func TestWeekRangeStartsOnMonday(t *testing.T) {
	seoul := zone(t, "Asia/Seoul")
	monday := time.Date(2026, 12, 21, 0, 0, 0, 0, seoul)
	for _, at := range []time.Time{monday, monday.AddDate(0, 0, 7).Add(-time.Nanosecond)} {
		from, to, err := WeekRange(at, seoul)
		if err != nil || !from.Equal(monday) || !to.Equal(monday.AddDate(0, 0, 7)) {
			t.Fatal(from, to, err)
		}
	}
}

func TestQueryRejectsBadRange(t *testing.T) {
	s := open(t, DefaultConfig())
	for _, r := range [][2]time.Time{
		{hour.Add(time.Minute), hour.Add(time.Hour)},
		{hour, hour.Add(time.Hour + time.Nanosecond)},
		{hour, hour},
		{hour, hour.Add(841 * time.Hour)},
	} {
		if _, err := s.Snapshot(t.Context(), r[0], r[1]); !errors.Is(err, ErrBadRange) {
			t.Errorf("Snapshot %v: %v", r, err)
		}
		if _, err := s.Merged(t.Context(), r[0], r[1]); !errors.Is(err, ErrBadRange) {
			t.Errorf("Merged %v: %v", r, err)
		}
	}
	if _, err := s.Snapshot(t.Context(), hour, hour.Add(840*time.Hour)); err != nil {
		t.Error(err)
	}
}
