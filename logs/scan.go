package logs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bot-loop/ops-board/internal/otlp"
)

const maxNameBytes = 200

// ErrTooManyTemplates는 템플릿 수가 상한을 넘은 것이다.
var ErrTooManyTemplates = errors.New("logs: 템플릿 수가 상한을 넘음")

// Config는 읽을 범위와 상한이다.
type Config struct {
	From, To     time.Time // [From, To)
	Location     *time.Location
	MaxTemplates int
	MaxLineBytes int
}

// Group은 서비스, scope, 템플릿이 같은 오류다.
type Group struct {
	Service, Scope, Template string
	Method, Route            string // 모든 줄에서 값이 같을 때만
	Count, Days              int
	First, Last              time.Time

	days, hours map[int64]bool // hours는 오류가 난 정시의 Unix 초
}

type groupKey struct{ service, scope, template string }

// Scanner는 로그 파일을 차례로 읽어 모은다.
type Scanner struct {
	cfg    Config
	groups map[groupKey]*Group
	// Records는 범위 안의 로그 기록 수, Errors는 그 가운데 오류, Unparsed는 시각, 서비스, 문장이 없는 기록이다.
	Records, Errors, Unparsed int
}

// NewScanner는 빈 Scanner를 만든다.
func NewScanner(cfg Config) *Scanner { return &Scanner{cfg: cfg, groups: map[groupKey]*Group{}} }

// Read는 한 줄에 요청 하나인 JSON Lines를 읽는다. 깨진 줄이 있으면 오류다. 오류 문구에 줄 내용은 넣지 않는다.
func (s *Scanner) Read(ctx context.Context, r io.Reader) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, min(64<<10, s.cfg.MaxLineBytes)), s.cfg.MaxLineBytes)
	n := 0
	for lines.Scan() {
		n++
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("logs: 읽기 중단: %w", err)
		}
		if strings.TrimSpace(lines.Text()) == "" {
			continue
		}
		resources, err := otlp.ParseLogs(lines.Bytes())
		if err != nil {
			return fmt.Errorf("logs: %d번째 줄: %w", n, err)
		}
		if err := s.add(resources); err != nil {
			return err
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("logs: %d번째 줄: %w", n+1, err)
	}
	return nil
}

func validName(v string) bool {
	return len(v) <= maxNameBytes && utf8.ValidString(v) && !strings.ContainsFunc(v, unicode.IsControl)
}

func (s *Scanner) add(resources []otlp.ResourceLogs) error {
	for _, resource := range resources {
		service, _ := otlp.String(resource.Resource.Attributes, "service.name")
		for _, scope := range resource.ScopeLogs {
			for _, record := range scope.LogRecords {
				nanos, ok := record.Nanos()
				if !ok {
					s.Unparsed++
					continue
				}
				at := time.Unix(0, nanos).UTC()
				if at.Before(s.cfg.From) || !at.Before(s.cfg.To) {
					continue
				}
				s.Records++
				name := string(scope.Scope.Name)
				if service == "" || !validName(service) || !validName(name) {
					s.Unparsed++
					continue
				}
				if !record.IsError() {
					continue
				}
				message, _ := record.Message()
				template := Template(message)
				if strings.TrimSpace(template) == "" {
					s.Unparsed++
					continue
				}
				s.Errors++
				if err := s.count(groupKey{service, name, template}, at, record.Attributes); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Scanner) count(key groupKey, at time.Time, attrs []otlp.Attribute) error {
	method, _ := otlp.String(attrs, "http.request.method")
	route, _ := otlp.String(attrs, "http.route")
	if method == "" || route == "" {
		method, route = "", ""
	}
	g := s.groups[key]
	if g == nil {
		if len(s.groups) >= s.cfg.MaxTemplates {
			return fmt.Errorf("%w: %d", ErrTooManyTemplates, s.cfg.MaxTemplates)
		}
		g = &Group{Service: key.service, Scope: key.scope, Template: key.template, Method: method, Route: route,
			First: at, Last: at, days: map[int64]bool{}, hours: map[int64]bool{}}
		s.groups[key] = g
	}
	// 한 줄이라도 다르거나 없으면 버린다. 한 번 비운 값은 다시 채우지 않는다.
	if g.Method != method || g.Route != route {
		g.Method, g.Route = "", ""
	}
	g.Count++
	if at.Before(g.First) {
		g.First = at
	}
	if at.After(g.Last) {
		g.Last = at
	}
	y, m, d := at.In(s.cfg.Location).Date()
	g.days[time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix()] = true
	g.Days = len(g.days)
	g.hours[at.Truncate(time.Hour).Unix()] = true
	return nil
}

// Templates는 서로 다른 템플릿 수다.
func (s *Scanner) Templates() int { return len(s.groups) }

// Alert는 알림이 열려 있던 기간이다. 열려 있으면 To가 zero다.
type Alert struct {
	Service  string
	From, To time.Time
}

// Select는 수와 날짜 수를 채운 묶음 가운데 알림 없이 난 시간이 있는 것을 순서대로 돌려준다.
// alerted는 모든 시간에 같은 서비스의 알림이 열려 있어 뺀 수다.
func (s *Scanner) Select(minCount, minDays int, alerts []Alert) (kept []Group, alerted int) {
	for _, g := range s.groups {
		if g.Count < minCount || g.Days < minDays {
			continue
		}
		if covered(*g, alerts) {
			alerted++
			continue
		}
		kept = append(kept, *g)
	}
	slices.SortFunc(kept, func(a, b Group) int {
		return strings.Compare(a.Service+"\x00"+a.Scope+"\x00"+a.Template, b.Service+"\x00"+b.Scope+"\x00"+b.Template)
	})
	return kept, alerted
}

func covered(g Group, alerts []Alert) bool {
	for hour := range g.hours {
		from := time.Unix(hour, 0)
		if !slices.ContainsFunc(alerts, func(a Alert) bool {
			return a.Service == g.Service && a.From.Before(from.Add(time.Hour)) && (a.To.IsZero() || a.To.After(from))
		}) {
			return false
		}
	}
	return true
}
