package proposal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/bot-loop/ops-board/alert"
	"github.com/bot-loop/ops-board/block"
	"github.com/bot-loop/ops-board/rules"
)

var now = time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)

func occurrence(subject string) alert.Occurrence {
	return alert.Occurrence{Fingerprint: alert.Fingerprint("slo-burn", subject), Number: 4, RuleID: "slo-burn",
		Subject: subject, Service: "demo-shop", Severity: alert.Ticket}
}

func TestNewMuteGolden(t *testing.T) {
	o := occurrence("demo-shop-latency")
	d, err := NewMute(o, []alert.Occurrence{o, occurrence("demo-shop-errors")}, 72*time.Hour, "이유", now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	fp := "9a1fcbd78574b024c470b043f95983e094b12accb27fb26423c16d013cf93f0d"
	sum := sha256.Sum256([]byte("mute_alert\x0041ebe215fcd35f36\x00alert:" + fp + "\x002026-12-22"))
	want := `{"schema":"ops-board.action_proposal.v1","id":"` + hex.EncodeToString(sum[:]) + `","action_type":"mute_alert",` +
		`"action_type_version":"41ebe215fcd35f36","requested_by":"bot:ops-board","params":{"alert":"alert:` + fp + `",` +
		`"matchers":["alertname=\"slo-burn\"","service=\"demo-shop\"","severity=\"ticket\"","subject=\"demo-shop-latency\""],` +
		`"duration":259200,"reason":"이유"},"reason":"이유","evidence_refs":["alert:` + fp + `/4"],"attachments":[],` +
		`"created_at":"2026-12-22T09:30:00Z"}`
	if string(got) != want {
		t.Errorf("%s", got)
	}
}

func TestNewMuteTicketOnly(t *testing.T) {
	o := occurrence("demo-shop-latency")
	o.Severity, o.Service = alert.Page, ""
	d, err := NewMute(o, nil, time.Hour, "이유", now)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`alertname="slo-burn"`, `severity="ticket"`, `subject="demo-shop-latency"`}
	if got := d.Params.(MuteParams).Matchers; !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

func TestNewMuteEscapesValue(t *testing.T) {
	d, err := NewMute(occurrence("a\"b\\c\nd"), nil, time.Hour, "이유", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Params.(MuteParams).Matchers[3]; got != `subject="a\"b\\c\nd"` {
		t.Errorf("%s", got)
	}
}

func validParams() (MuteParams, map[string]string) {
	return MuteParams{Alert: "alert:x", Duration: 3600, Reason: "이유",
			Matchers: []string{`alertname="r"`, `severity="ticket"`, `subject="s"`}},
		map[string]string{"alertname": "r", "severity": "ticket", "subject": "s", "service": "a"}
}

func TestCheckMuteRejects(t *testing.T) {
	p, target := validParams()
	other := map[string]string{"alertname": "r", "severity": "ticket", "subject": "other"}
	if err := CheckMute(p, target, []map[string]string{other}); err != nil {
		t.Fatal(err)
	}
	edge := p
	edge.Duration, edge.Reason = 604800, strings.Repeat("가", 512)
	if err := CheckMute(edge, target, nil); err != nil {
		t.Fatal(err)
	}
	matcher := func(i int, m string) func(*MuteParams) {
		return func(p *MuteParams) { p.Matchers[i] = m }
	}
	drop := func(i int) func(*MuteParams) {
		return func(p *MuteParams) { p.Matchers = slices.Delete(p.Matchers, i, i+1) }
	}
	many := func(p *MuteParams) {
		for i := range 14 {
			p.Matchers = append(p.Matchers, "l"+string(rune('a'+i))+`="v"`)
		}
	}
	for name, c := range map[string]struct {
		change func(*MuteParams)
		others []map[string]string
		msg    string
	}{
		"regex":               {matcher(2, `subject=~"s"`), nil, "=만"},
		"negative":            {matcher(2, `subject!="t"`), nil, "=만"},
		"negative_regex":      {matcher(2, `subject!~"t"`), nil, "=만"},
		"unquoted":            {matcher(2, `subject=s`), nil, "=만"},
		"empty_value":         {func(p *MuteParams) { p.Matchers = append(p.Matchers, `team=""`) }, nil, "빈 값"},
		"repeated_name":       {func(p *MuteParams) { p.Matchers = append(p.Matchers, `subject="s"`) }, nil, "반복"},
		"too_many":            {many, nil, "16개"},
		"long_matcher":        {matcher(2, `subject="`+strings.Repeat("s", 250)+`"`), nil, "256바이트"},
		"no_alertname":        {drop(0), nil, "alertname 매처 없음"},
		"no_severity":         {drop(1), nil, "severity 매처 없음"},
		"no_subject":          {drop(2), nil, "subject 매처 없음"},
		"misses_target":       {matcher(2, `subject="t"`), nil, "대상 알림"},
		"matches_other_alert": {func(*MuteParams) {}, []map[string]string{other, target}, "다른 알림"},
		"empty_reason":        {func(p *MuteParams) { p.Reason = " " }, nil, "비어"},
		"long_reason":         {func(p *MuteParams) { p.Reason = strings.Repeat("a", 513) }, nil, "512자"},
		"no_duration":         {func(p *MuteParams) { p.Duration = 0 }, nil, "duration"},
		"negative_duration":   {func(p *MuteParams) { p.Duration = -1 }, nil, "duration"},
		"over_seven_days":     {func(p *MuteParams) { p.Duration = 604801 }, nil, "duration"},
	} {
		t.Run(name, func(t *testing.T) {
			p, target := validParams()
			c.change(&p)
			err := CheckMute(p, target, c.others)
			if !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), c.msg) {
				t.Errorf("%v", err)
			}
		})
	}
}

func TestNewMuteRejects(t *testing.T) {
	if _, err := NewMute(occurrence("s"), nil, 0, "이유", now); !errors.Is(err, ErrRejected) {
		t.Error(err)
	}
}

func TestActionDefinitionsMatch(t *testing.T) {
	t.Run("mute_alert", func(t *testing.T) {
		data, err := os.ReadFile("testdata/mute_alert.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:8]) != ActionMuteVersion {
			t.Errorf("버전 %x", sum[:8])
		}
		var def struct {
			ID         string
			Parameters []struct {
				Name     string
				Required bool
				Max      int `yaml:"max"`
				MaxItems int `yaml:"max_items"`
				ItemByte int `yaml:"max_item_bytes"`
				MaxBytes int `yaml:"max_bytes"`
			}
		}
		if err := yaml.Load(data, &def); err != nil {
			t.Fatal(err)
		}
		var names, fields []string
		limits := map[string]int{}
		for _, p := range def.Parameters {
			names = append(names, p.Name)
			if !p.Required {
				t.Errorf("%s가 필수가 아님", p.Name)
			}
			limits[p.Name] = p.Max + p.MaxItems*1000 + p.ItemByte + p.MaxBytes
		}
		for f := range reflect.TypeFor[MuteParams]().Fields() {
			fields = append(fields, f.Tag.Get("json")) // omitempty가 붙으면 이름이 달라져 실패한다
		}
		if def.ID != ActionMute || !slices.Equal(names, fields) {
			t.Errorf("%s %v %v", def.ID, names, fields)
		}
		if limits["duration"] != maxMuteSeconds || limits["matchers"] != maxMatchers*1000+maxMatcherBytes ||
			limits["reason"] != maxReasonBytes {
			t.Errorf("%v", limits)
		}
	})
	t.Run("block_ip", func(t *testing.T) {
		data, err := os.ReadFile("testdata/block_ip.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:8]) != ActionBlockVersion {
			t.Errorf("버전 %x", sum[:8])
		}
		var def struct {
			ID         string
			Parameters []struct {
				Name     string
				Required bool
				Max      int `yaml:"max"`
			}
			Validation []struct {
				ID   string
				Rule struct{ Args map[string]any }
			}
			Submission struct {
				Approvals int
				ExpiresIn int `yaml:"expires_in"`
			}
			Limits struct {
				PerDay int `yaml:"per_day"`
			}
		}
		if err := yaml.Load(data, &def); err != nil {
			t.Fatal(err)
		}
		var names, fields []string
		limits := map[string]int{}
		for _, p := range def.Parameters {
			names = append(names, p.Name)
			if !p.Required {
				t.Errorf("%s가 필수가 아님", p.Name)
			}
			limits[p.Name] = p.Max
		}
		for f := range reflect.TypeFor[BlockParams]().Fields() {
			fields = append(fields, f.Tag.Get("json"))
		}
		if def.ID != ActionBlock || !slices.Equal(names, fields) {
			t.Errorf("%s %v %v", def.ID, names, fields)
		}
		width := map[string]any{}
		for _, v := range def.Validation {
			if v.ID == "max_width" {
				width = v.Rule.Args
			}
		}
		if width["v4"] != block.MinBitsV4 || width["v6"] != block.MinBitsV6 {
			t.Errorf("폭 %v", width)
		}
		if limits["ttl"] != int(block.MaxTTL/time.Second) || def.Submission.Approvals != block.Approvals ||
			def.Submission.ExpiresIn != int(block.ApprovalValid/time.Second) || def.Limits.PerDay != block.MaxPerDay {
			t.Errorf("%v %+v %+v", limits, def.Submission, def.Limits)
		}
	})
	t.Run("create_issue", func(t *testing.T) {
		data, err := os.ReadFile("testdata/create_issue.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:8]) != ActionIssueVersion {
			t.Errorf("버전 %x", sum[:8])
		}
		var def struct {
			ID         string
			Parameters []struct {
				Name     string
				Required bool
				MaxItems int `yaml:"max_items"`
				ItemByte int `yaml:"max_item_bytes"`
				MaxBytes int `yaml:"max_bytes"`
			}
		}
		if err := yaml.Load(data, &def); err != nil {
			t.Fatal(err)
		}
		// 필수가 아닌 파라미터만 omitempty다.
		var want, fields []string
		limits := map[string]int{}
		for _, p := range def.Parameters {
			if !p.Required {
				p.Name += ",omitempty"
			}
			want = append(want, p.Name)
			limits[p.Name] = p.MaxBytes + p.MaxItems*1000 + p.ItemByte
		}
		for f := range reflect.TypeFor[IssueParams]().Fields() {
			fields = append(fields, f.Tag.Get("json"))
		}
		if def.ID != ActionIssue || !slices.Equal(want, fields) {
			t.Errorf("%s %v %v", def.ID, want, fields)
		}
		if limits["title"] != maxTitleBytes || limits["body"] != maxBodyBytes || limits["dedupe_key"] < sha256.Size*2 {
			t.Errorf("%v", limits)
		}
		// rules가 지키는 상한. 규칙 파일 검사가 같은 값에서 갈리는지 본다.
		for name, target := range map[string]struct {
			container, labels int
			label             int
			ok                bool
		}{
			"at_limit":  {limits["container"], limits["labels,omitempty"] / 1000, limits["labels,omitempty"] % 1000, true},
			"container": {limits["container"] + 1, 1, 1, false},
			"labels":    {10, limits["labels,omitempty"]/1000 + 1, 1, false},
			"label":     {10, 1, limits["labels,omitempty"]%1000 + 1, false},
		} {
			labels := slices.Repeat([]string{strings.Repeat("l", target.label)}, target.labels)
			file := "schema: ops-board.issue_targets.v1\nid: issue-targets\ntargets:\n  - {service: s, tracker: github, container: a/" +
				strings.Repeat("b", target.container-2) + ", labels: [" + strings.Join(labels, ", ") + "]}\n"
			if _, err := rules.LoadIssueTargets(strings.NewReader(file)); (err == nil) != target.ok {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}

func TestOutboxSameIDOnce(t *testing.T) {
	out := Outbox{Dir: filepath.Join(t.TempDir(), "proposals")}
	d, err := NewMute(occurrence("s"), nil, time.Hour, "처음", now)
	if err != nil {
		t.Fatal(err)
	}
	d.Attachments = []Attachment{{Name: "body.md", SHA256: "x", Size: 2, Bytes: []byte("first-body")}}
	if err := out.Submit(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	d.Reason, d.Attachments[0].Bytes = "다음", []byte("second-body")
	if err := out.Submit(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join(out.Dir, d.ID+".json"))
	if err != nil || !strings.Contains(string(doc), `"reason":"처음"`) || strings.Contains(string(doc), "first-body") {
		t.Errorf("%s %v", doc, err)
	}
	body, err := os.ReadFile(filepath.Join(out.Dir, d.ID+".body.md"))
	if err != nil || string(body) != "first-body" {
		t.Errorf("%s %v", body, err)
	}
	if entries, err := os.ReadDir(out.Dir); err != nil || len(entries) != 2 {
		t.Errorf("%v %v", entries, err)
	}
}

func TestOutboxAttachmentFailureLeavesNoDocument(t *testing.T) {
	out := Outbox{Dir: t.TempDir()}
	d, err := NewMute(occurrence("s"), nil, time.Hour, "이유", now)
	if err != nil {
		t.Fatal(err)
	}
	d.Attachments = []Attachment{{Name: "no-such-dir/body.md"}}
	if err := out.Submit(t.Context(), d); err == nil {
		t.Fatal("오류 없음")
	}
	if entries, err := os.ReadDir(out.Dir); err != nil || len(entries) != 0 {
		t.Errorf("%v %v", entries, err)
	}
}

// Prepare 중간에 실패하면 먼저 쓴 임시 파일도 지운다.
func TestOutboxPrepareFailureLeavesNothing(t *testing.T) {
	out := Outbox{Dir: t.TempDir()}
	d := Document{ID: "id", Attachments: []Attachment{{Name: "body.md"}, {Name: "no-such-dir/body.md"}}}
	if _, err := out.Prepare(t.Context(), d); err == nil {
		t.Fatal("오류 없음")
	}
	if entries, err := os.ReadDir(out.Dir); err != nil || len(entries) != 0 {
		t.Errorf("%v %v", entries, err)
	}
}

// Commit 전에는 받는 쪽이 보는 이름이 없고, Discard는 임시 파일을 지운다.
func TestOutboxPrepareHidesDocument(t *testing.T) {
	out := Outbox{Dir: t.TempDir()}
	p, err := out.Prepare(t.Context(), Document{ID: "id", Attachments: []Attachment{{Name: "body.md"}}})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out.Dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("%v %v", entries, err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("%s", e.Name())
		}
	}
	if err := p.Discard(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(out.Dir); err != nil || len(entries) != 0 {
		t.Errorf("%v %v", entries, err)
	}
}

// 받는 쪽 계정은 그룹으로 읽는다. 문서와 첨부 모두 0640이어야 한다.
func TestOutboxFileMode(t *testing.T) {
	out := Outbox{Dir: t.TempDir()}
	d := Document{ID: "id", Attachments: []Attachment{{Name: "body.md", Bytes: []byte("본문")}}}
	if err := out.Submit(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"id.json", "id.body.md"} {
		info, err := os.Stat(filepath.Join(out.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != 0o640 {
			t.Errorf("%s: %v", name, info.Mode())
		}
	}
}
