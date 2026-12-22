package rules

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/bot-loop/ops-board/sketch"
)

// DayState는 업무일 하루의 업무 시간대 상태다.
type DayState string

const (
	DaySlow       DayState = "slow"        // p50 >= levels_ms[0]
	DayOK         DayState = "ok"          // p50 < levels_ms[0]
	DayLowTraffic DayState = "low_traffic" // 0 < 요청 수 < min_requests_per_day
	DayNoRequests DayState = "no_requests" // 다른 엔드포인트의 자료는 있고 이 엔드포인트는 0건
	DayNoData     DayState = "no_data"     // 요청이 0건이고, 받은 span이 없거나 키 수 상한으로 버린 날
)

// Day는 업무일 하루의 값이다.
type Day struct {
	Date     string // 현지 날짜 2006-01-02
	State    DayState
	Requests int64
	P50MS    float64 // 요청이 없으면 0이고 JSON에는 null
}

// MarshalJSON은 요청이 없는 날의 p50을 null로, 나머지는 소수 셋째 자리로 낸다.
func (d Day) MarshalJSON() ([]byte, error) {
	var p50 *float64
	if d.Requests > 0 {
		v := math.Round(d.P50MS*1000) / 1000
		p50 = &v
	}
	var b bytes.Buffer
	err := json.NewEncoder(&b).Encode(struct {
		Date     string   `json:"date"`
		State    DayState `json:"state"`
		Requests int64    `json:"requests"`
		P50MS    *float64 `json:"p50_ms"`
	}{d.Date, d.State, d.Requests, p50})
	return b.Bytes(), err
}

// Verdict는 규칙 판정이다.
type Verdict string

const (
	Satisfied    Verdict = "satisfied"
	NotSatisfied Verdict = "not_satisfied"
	Undecided    Verdict = "undecided"
)

// Endpoint는 키 하나의 판정 결과다.
type Endpoint struct {
	sketch.Key
	Verdict               Verdict
	LevelMS               float64 // 만족한 가장 높은 기준. 만족하지 않으면 0
	SlowDays, UnknownDays int     // levels_ms[0] 기준
	SlowHours             int
	Days                  []Day // 업무일만, 날짜 오름차순
}

// StoppedEndpoint는 평소 오던 시간대에 요청이 0이 된 키다.
type StoppedEndpoint struct {
	sketch.Key
	LastRequestHour time.Time // 요청이 있던 마지막 창의 시작(UTC)
	ActiveDays      int
}

// Report는 하루치 판정 결과다.
type Report struct {
	Date          string
	Collected     bool        // false면 판정 불가
	EmptyHours    []time.Time // 그날 업무 시간대에서 받은 span이 0인 창
	KeyLimitHours []time.Time // 그날 업무 시간대에서 키 수 상한으로 버린 span이 있는 창
	Endpoints     []Endpoint  // 기간 안에 자료가 있는 모든 키. 서비스, 메서드, 라우트의 바이트 순서
	Stopped       []StoppedEndpoint
}

// Reader는 *sketch.Store가 만족한다.
type Reader interface {
	Merged(ctx context.Context, from, to time.Time) ([]sketch.Aggregate, error)
	Snapshot(ctx context.Context, from, to time.Time) (sketch.Snapshot, error)
}

// EndpointID는 ontology의 객체 ID다. 예: endpoint:api/GET /orders/{id}
func EndpointID(k sketch.Key) string {
	return "endpoint:" + k.Service + "/" + k.Method + " " + k.Route
}

// businessHours는 day의 업무 시간대를 UTC로 돌려준다. day는 연월일만 쓴다.
func (s Slow) businessHours(day time.Time, loc *time.Location) (from, to time.Time) {
	y, m, d := day.Date()
	return time.Date(y, m, d, s.BusinessHours.From, 0, 0, 0, loc).UTC(),
		time.Date(y, m, d, s.BusinessHours.To, 0, 0, 0, loc).UTC()
}

// LatestDay는 업무 시간대가 closed 이전에 끝난 가장 최근 업무일이다.
func LatestDay(rule Slow, closed time.Time) (string, error) {
	loc, err := time.LoadLocation(rule.Timezone)
	if err != nil {
		return "", fmt.Errorf("%w: timezone: %w", ErrBadRule, err)
	}
	y, m, d := closed.In(loc).Date()
	day := time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	// 업무 요일이 하나뿐이어도 오늘과 지난 7일 안에 끝난 업무일이 있다.
	for range 8 {
		if _, to := rule.businessHours(day, loc); rule.businessDay(day.Weekday()) && !to.After(closed) {
			return day.Format(time.DateOnly), nil
		}
		day = day.AddDate(0, 0, -1)
	}
	return "", fmt.Errorf("%w: business_days %v", ErrBadRule, rule.BusinessDays)
}

// hourValue는 키 하나의 시간 창 값이다.
type hourValue struct {
	requests int64
	p50      float64
}

// period는 판정에 읽은 자료다. 시각은 창 시작의 Unix 초다.
type period struct {
	hours           map[sketch.Key]map[int64]hourValue
	received, limit map[int64]int64
}

func (p period) sum(m map[int64]int64, from, to time.Time) (n int64) {
	for t := from; t.Before(to); t = t.Add(time.Hour) {
		n += m[t.Unix()]
	}
	return n
}

// requests는 [from, to)에서 키 하나의 요청 수다.
func (p period) requests(k sketch.Key, from, to time.Time) (n int64) {
	for t := from; t.Before(to); t = t.Add(time.Hour) {
		n += p.hours[k][t.Unix()].requests
	}
	return n
}

// businessDay는 업무일 하루의 업무 시간대와 그 시간대를 병합한 값이다.
type businessDay struct {
	date     time.Time
	from, to time.Time
	merged   map[sketch.Key]sketch.Aggregate
}

// EvaluateSlow는 date를 포함한 최근 lookback_days일로 판정한다. closed는 export.LastClosed 값이다.
func EvaluateSlow(ctx context.Context, r Reader, rule Slow, date string, closed time.Time) (Report, error) {
	loc, err := time.LoadLocation(rule.Timezone)
	if err != nil {
		return Report{}, fmt.Errorf("%w: timezone: %w", ErrBadRule, err)
	}
	last, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return Report{}, fmt.Errorf("%w: %q", ErrBadDate, date)
	}
	last = last.Add(12 * time.Hour)
	if !rule.businessDay(last.Weekday()) {
		return Report{}, fmt.Errorf("%w: %s", ErrNotBusinessDay, date)
	}
	from, to := rule.businessHours(last, loc)
	if to.After(closed) {
		return Report{}, fmt.Errorf("%w: %s의 끝 %s, 마지막으로 닫힌 시각 %s",
			ErrDayOpen, date, to.Format(time.RFC3339), closed.UTC().Format(time.RFC3339))
	}

	first := last.AddDate(0, 0, 1-rule.LookbackDays)
	start, _, err := sketch.DayRange(time.Date(first.Year(), first.Month(), first.Day(), 12, 0, 0, 0, loc), loc)
	if err != nil {
		return Report{}, err
	}
	_, end, err := sketch.DayRange(time.Date(last.Year(), last.Month(), last.Day(), 12, 0, 0, 0, loc), loc)
	if err != nil {
		return Report{}, err
	}
	// 업무 시간 밖의 창도 slow_hours에 세지만, 아직 닫히지 않은 창은 읽지 않는다.
	if end.After(closed) {
		end = closed.UTC()
	}
	snap, err := r.Snapshot(ctx, start, end)
	if err != nil {
		return Report{}, err
	}
	p := period{hours: map[sketch.Key]map[int64]hourValue{}, received: map[int64]int64{}, limit: map[int64]int64{}}
	for _, st := range snap.Stats {
		p.received[st.Start.Unix()], p.limit[st.Start.Unix()] = st.Received, st.KeyLimit
	}
	for _, w := range snap.Windows {
		if p.hours[w.Key] == nil {
			p.hours[w.Key] = map[int64]hourValue{}
		}
		p.hours[w.Key][w.Start.Unix()] = hourValue{w.Requests, w.P50}
	}

	// 마지막 원소가 date다.
	var days []businessDay
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		if !rule.businessDay(day.Weekday()) {
			continue
		}
		d := businessDay{date: day, merged: map[sketch.Key]sketch.Aggregate{}}
		d.from, d.to = rule.businessHours(day, loc)
		merged, err := r.Merged(ctx, d.from, d.to)
		if err != nil {
			return Report{}, err
		}
		for _, a := range merged {
			d.merged[a.Key] = a
		}
		days = append(days, d)
	}

	rep := Report{Date: date}
	for t := from; t.Before(to); t = t.Add(time.Hour) {
		if p.received[t.Unix()] == 0 {
			rep.EmptyHours = append(rep.EmptyHours, t)
		}
		if p.limit[t.Unix()] > 0 {
			rep.KeyLimitHours = append(rep.KeyLimitHours, t)
		}
	}
	quiet := to.Add(-time.Duration(rule.Stopped.QuietHours) * time.Hour)
	rep.Collected = p.sum(p.received, quiet, to) > 0
	// 상한으로 버린 시간대에는 요청 0이 정지인지 알 수 없다.
	judgeStopped := rep.Collected && p.sum(p.limit, quiet, to) == 0

	keys := make([]sketch.Key, 0, len(p.hours))
	for k := range p.hours {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b sketch.Key) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Method, b.Method), cmp.Compare(a.Route, b.Route))
	})
	for _, k := range keys {
		rep.Endpoints = append(rep.Endpoints, rule.judge(k, p, days))
		if !judgeStopped {
			continue
		}
		if s, ok := rule.stopped(k, p, days); ok {
			rep.Stopped = append(rep.Stopped, s)
		}
	}
	return rep, nil
}

func (s Slow) dayState(d businessDay, p period, a sketch.Aggregate) DayState {
	switch {
	case a.Requests >= s.MinRequestsPerDay:
		if a.P50 >= s.LevelsMS[0] {
			return DaySlow
		}
		return DayOK
	case a.Requests > 0:
		return DayLowTraffic
	case p.sum(p.received, d.from, d.to) == 0 || p.sum(p.limit, d.from, d.to) > 0:
		return DayNoData
	default:
		return DayNoRequests
	}
}

func (s Slow) judge(k sketch.Key, p period, days []businessDay) Endpoint {
	e := Endpoint{Key: k}
	atLevel := make([]int, len(s.LevelsMS))
	for _, d := range days {
		a := d.merged[k]
		state := s.dayState(d, p, a)
		switch state {
		case DaySlow:
			e.SlowDays++
		case DayLowTraffic, DayNoRequests, DayNoData:
			e.UnknownDays++
		}
		if state == DaySlow || state == DayOK {
			for i, level := range s.LevelsMS {
				if a.P50 >= level {
					atLevel[i]++
				}
			}
		}
		e.Days = append(e.Days, Day{Date: d.date.Format(time.DateOnly), State: state, Requests: a.Requests, P50MS: a.P50})
	}
	switch {
	case e.SlowDays >= s.MinSlowDays:
		e.Verdict = Satisfied
		for i, n := range atLevel {
			if n >= s.MinSlowDays {
				e.LevelMS = s.LevelsMS[i]
			}
		}
	case e.SlowDays+e.UnknownDays < s.MinSlowDays:
		e.Verdict = NotSatisfied
	default:
		e.Verdict = Undecided
	}
	for _, v := range p.hours[k] {
		if v.requests >= s.MinRequestsPerHour && v.p50 >= s.LevelsMS[0] {
			e.SlowHours++
		}
	}
	return e
}

// stopped는 date의 마지막 quiet_hours시간에 요청이 0이고, 같은 시간대에 요청이 오던 앞선 업무일이 충분한지 본다.
func (s Slow) stopped(k sketch.Key, p period, days []businessDay) (StoppedEndpoint, bool) {
	quiet := time.Duration(s.Stopped.QuietHours) * time.Hour
	today := days[len(days)-1]
	if p.requests(k, today.to.Add(-quiet), today.to) > 0 {
		return StoppedEndpoint{}, false
	}
	out := StoppedEndpoint{Key: k}
	for _, d := range days[:len(days)-1] {
		if p.requests(k, d.to.Add(-quiet), d.to) >= s.Stopped.MinRequests {
			out.ActiveDays++
		}
	}
	if out.ActiveDays < s.Stopped.MinActiveDays {
		return StoppedEndpoint{}, false
	}
	for start := range p.hours[k] {
		if t := time.Unix(start, 0).UTC(); t.Before(today.to) && t.After(out.LastRequestHour) {
			out.LastRequestHour = t
		}
	}
	return out, true
}
