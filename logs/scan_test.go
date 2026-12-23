package logs

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var (
	seoul  = time.FixedZone("KST", 9*3600)
	monday = time.Date(2026, 12, 14, 0, 0, 0, 0, seoul)
)

func config() Config {
	return Config{From: monday, To: monday.AddDate(0, 0, 7), Location: seoul, MaxTemplates: 100, MaxLineBytes: 1 << 20}
}

func line(service, body string, at time.Time, attrs ...string) string {
	var a []string
	for i := 0; i+1 < len(attrs); i += 2 {
		a = append(a, fmt.Sprintf(`{"key":%q,"value":{"stringValue":%q}}`, attrs[i], attrs[i+1]))
	}
	return fmt.Sprintf(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":%q}}]},`+
		`"scopeLogs":[{"scope":{"name":"w"},"logRecords":[{"timeUnixNano":"%d","severityNumber":17,"body":{"stringValue":%q},`+
		`"attributes":[%s]}]}]}]}`+"\n", service, at.UnixNano(), body, strings.Join(a, ","))
}

func scanned(t *testing.T, lines ...string) *Scanner {
	t.Helper()
	s := NewScanner(config())
	if err := s.Read(t.Context(), strings.NewReader(strings.Join(lines, ""))); err != nil {
		t.Fatal(err)
	}
	return s
}

// hours는 오류를 월요일 10시와 화요일 10시에 낸다.
func hours() *[2]time.Time {
	return &[2]time.Time{monday.Add(10*time.Hour + 30*time.Minute), monday.Add(34*time.Hour + 30*time.Minute)}
}

func TestScanDropsAlertedErrors(t *testing.T) {
	at := hours()
	s := scanned(t, line("a", "boom", at[0]), line("a", "boom", at[1]))
	alerts := []Alert{
		{Service: "a", From: at[0].Add(10 * time.Minute), To: at[0].Add(20 * time.Minute)}, // 같은 시간 안
		{Service: "a", From: at[1].Add(-24 * time.Hour)},                                   // 아직 열림
	}
	if kept, alerted := s.Select(1, 1, alerts); len(kept) != 0 || alerted != 1 {
		t.Fatalf("kept = %+v, alerted = %d", kept, alerted)
	}
}

func TestScanKeepsPartlyAlerted(t *testing.T) {
	at := hours()
	s := scanned(t, line("a", "boom", at[0]), line("a", "boom", at[1]))
	for name, alerts := range map[string][]Alert{
		"one_hour":      {{Service: "a", From: at[0], To: at[0].Add(time.Minute)}},
		"other_service": {{Service: "b", From: monday}},
		"ended_before":  {{Service: "a", From: monday, To: monday.Add(10 * time.Hour)}},
		"started_after": {{Service: "a", From: monday.Add(35 * time.Hour)}},
		"none":          nil,
	} {
		if kept, alerted := s.Select(1, 1, alerts); len(kept) != 1 || alerted != 0 {
			t.Errorf("%s: kept = %+v, alerted = %d", name, kept, alerted)
		}
	}
}

func TestScanCountsAndThresholds(t *testing.T) {
	at := hours()
	s := scanned(t,
		line("a", "boom 1", at[0]), line("a", "boom 2", at[1]), line("a", "boom 3", at[1]),
		line("a", "old", monday.Add(-time.Nanosecond)), line("a", "new", monday.AddDate(0, 0, 7)),
		line("", "no service", at[0]), line("a", " ", at[0]), line("a", "no time", time.Unix(0, 0)),
		"\n")
	if s.Records != 5 || s.Errors != 3 || s.Unparsed != 3 || s.Templates() != 1 {
		t.Fatalf("records %d errors %d unparsed %d templates %d", s.Records, s.Errors, s.Unparsed, s.Templates())
	}
	kept, _ := s.Select(3, 2, nil)
	if len(kept) != 1 || kept[0].Count != 3 || kept[0].Days != 2 || !kept[0].First.Equal(at[0]) || !kept[0].Last.Equal(at[1]) {
		t.Fatalf("%+v", kept)
	}
	for _, least := range [][2]int{{4, 1}, {1, 3}} {
		if kept, _ := s.Select(least[0], least[1], nil); len(kept) != 0 {
			t.Errorf("%v: %+v", least, kept)
		}
	}
}

func TestScanKeepsRouteOnlyWhenAllLinesAgree(t *testing.T) {
	at := hours()
	pair := []string{"http.request.method", "GET", "http.route", "/x"}
	for name, c := range map[string]struct {
		second []string
		route  string
	}{
		"same":        {pair, "/x"},
		"other_route": {[]string{"http.request.method", "GET", "http.route", "/y"}, ""},
		"missing":     {nil, ""},
	} {
		// 달라진 뒤의 같은 값이 다시 채우지 않아야 한다.
		s := scanned(t, line("a", "boom", at[0], pair...), line("a", "boom", at[0], c.second...), line("a", "boom", at[0], pair...))
		if kept, _ := s.Select(1, 1, nil); kept[0].Route != c.route || (kept[0].Method == "") != (c.route == "") {
			t.Errorf("%s: %+v", name, kept[0])
		}
	}
}

func TestScanRejects(t *testing.T) {
	cfg := config()
	cfg.MaxTemplates = 1
	err := NewScanner(cfg).Read(t.Context(), strings.NewReader(line("a", "x", monday)+line("a", "y", monday)))
	if !errors.Is(err, ErrTooManyTemplates) {
		t.Errorf("상한: %v", err)
	}
	for name, input := range map[string]string{
		"broken":   "{secret\n",
		"spans":    `{"resourceSpans":[]}` + "\n",
		"too_long": `{"resourceLogs":[],"x":"` + strings.Repeat("a", 2<<20) + `"}` + "\n",
	} {
		err := NewScanner(config()).Read(t.Context(), strings.NewReader(input))
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// 서비스와 scope 이름은 외부 입력이라 길거나 제어 문자가 있으면 읽지 못한 것으로 센다.
func TestScanRejectsNames(t *testing.T) {
	limit, long := strings.Repeat("n", maxNameBytes), strings.Repeat("n", maxNameBytes+1)
	named := func(service, scope string) string {
		return strings.Replace(line(service, "boom", monday), `"name":"w"`, fmt.Sprintf(`"name":%q`, scope), 1)
	}
	for name, c := range map[string]struct {
		service, scope   string
		errors, unparsed int
	}{
		"at_limit":        {limit, limit, 1, 0},
		"long_service":    {long, "w", 0, 1},
		"long_scope":      {"a", long, 0, 1},
		"control_service": {"a\nb", "w", 0, 1},
		"control_scope":   {"a", "w\tx", 0, 1},
	} {
		s := scanned(t, named(c.service, c.scope))
		if s.Errors != c.errors || s.Unparsed != c.unparsed || s.Templates() != c.errors {
			t.Errorf("%s: errors %d unparsed %d templates %d", name, s.Errors, s.Unparsed, s.Templates())
		}
	}
}
