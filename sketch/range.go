package sketch

import (
	"fmt"
	"time"
)

// maxRange는 한 번에 읽는 최대 범위(35일)다.
const maxRange = 840 * time.Hour

func onHour(t time.Time) bool { return t.Equal(t.Truncate(time.Hour)) }

func checkRange(from, to time.Time) error {
	if !onHour(from) || !onHour(to) || !from.Before(to) || to.Sub(from) > maxRange {
		return fmt.Errorf("%w: [%s, %s)", ErrBadRange, from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

// dayStart는 loc 기준 그 날짜의 첫 시각이다. 서머타임으로 자정이 없는 날은 time.Date가
// 전날 23시를 돌려줄 수 있어 한 시간 뒤로 옮긴다.
func dayStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	start := time.Date(year, month, day, 0, 0, 0, 0, loc)
	if start.Day() != time.Date(year, month, day, 12, 0, 0, 0, loc).Day() {
		start = start.Add(time.Hour)
	}
	return start
}

func daysFrom(t time.Time, loc *time.Location, offset, length int) (from, to time.Time, err error) {
	y, m, d := t.In(loc).Date()
	from = dayStart(y, m, d+offset, loc).UTC()
	to = dayStart(y, m, d+offset+length, loc).UTC()
	if !onHour(from) || !onHour(to) {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: %s의 하루 경계가 UTC 정시가 아님", ErrBadRange, loc)
	}
	return from, to, nil
}

// DayRange는 t가 속한 loc 기준 하루를 UTC로 돌려준다.
func DayRange(t time.Time, loc *time.Location) (from, to time.Time, err error) {
	return daysFrom(t, loc, 0, 1)
}

// WeekRange는 t가 속한 loc 기준 ISO 주(월요일 시작)를 UTC로 돌려준다.
func WeekRange(t time.Time, loc *time.Location) (from, to time.Time, err error) {
	sinceMonday := (int(t.In(loc).Weekday()) + 6) % 7
	return daysFrom(t, loc, -sinceMonday, 7)
}
