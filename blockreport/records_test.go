package blockreport

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/bot-loop/ops-board/rules"
)

// 값 하나씩을 바꿔 거부를 확인하는 바탕이다.
var oneRecord = `{"schema":"ops-board.block_records.v1","as_of":"2027-01-04T00:30:00Z",
"proposals":[{"id":"` + strings.Repeat("a", 64) + `","submitted_at":"2026-12-28T01:01:00Z",
"approved_at":["2026-12-28T01:04:00Z"],
"execution":{"started_at":"2026-12-28T01:09:05Z","result":"applied","readback_ok":true},
"wrong_block_at":null}],
"gateways":[{"name":"local-envoy","observed_at":"2027-01-04T00:20:00Z",
"rules":[{"cidr":"203.0.113.7/32","expires_at":"2026-12-28T02:09:05Z"}]}]}`

func TestLoadRecords(t *testing.T) {
	got, err := Load(strings.NewReader(oneRecord))
	if err != nil {
		t.Fatal(err)
	}
	p := got.Proposals[0]
	if len(p.ApprovedAt) != 1 || p.Execution == nil || !*p.Execution.ReadbackOK || p.WrongBlockAt != nil ||
		got.Gateways[0].Rules[0].CIDR.String() != "203.0.113.7/32" {
		t.Fatalf("%+v", got)
	}
}

func TestLoadRecordsRejects(t *testing.T) {
	first := oneRecord[strings.Index(oneRecord, `{"id"`):strings.Index(oneRecord, `],
"gateways"`)]
	gateway := oneRecord[strings.Index(oneRecord, `{"name"`) : len(oneRecord)-2]
	gateways := oneRecord[strings.Index(oneRecord, `,
"gateways"`) : len(oneRecord)-1]
	for name, edit := range map[string][2]string{
		"approver":          {`"wrong_block_at":null`, `"wrong_block_at":null,"approvers":["person:a"]`},
		"unknown_top":       {`"as_of"`, `"extra":1,"as_of"`},
		"other_case":        {`"as_of"`, `"As_Of"`},
		"unknown_execution": {`"result"`, `"by":"x","result"`},
		"no_gateways":       {gateways, ""},
		"null_gateways":     {gateways, `,"gateways":null`},
		"no_rules": {`,
"rules":[{"cidr":"203.0.113.7/32","expires_at":"2026-12-28T02:09:05Z"}]`, ""},
		"no_expires_at":  {`,"expires_at":"2026-12-28T02:09:05Z"`, ""},
		"no_readback_ok": {`,"readback_ok":true`, ""},
		"no_execution":   {`"execution":{"started_at":"2026-12-28T01:09:05Z","result":"applied","readback_ok":true},`, ""},
		"no_wrong_block_at": {`,
"wrong_block_at":null`, ""},
		"null_approved_at":          {`["2026-12-28T01:04:00Z"]`, `null`},
		"null_approval_item":        {`["2026-12-28T01:04:00Z"]`, `[null]`},
		"null_submitted_at":         {`"2026-12-28T01:01:00Z"`, `null`},
		"bad_time":                  {`"2026-12-28T01:01:00Z"`, `"2026-12-28 01:01:00"`},
		"approved_before_submitted": {`"2026-12-28T01:04:00Z"`, `"2026-12-28T01:00:59Z"`},
		"schema":                    {"block_records.v1", "block_records.v2"},
		"short_id":                  {strings.Repeat("a", 64), strings.Repeat("a", 63)},
		"upper_id":                  {strings.Repeat("a", 64), strings.Repeat("A", 64)},
		"duplicate_id":              {first, first + "," + first},
		"duplicate_key_top":         {`"as_of"`, `"proposals":[{"id":"x"}],"as_of"`},
		"duplicate_key_escaped":     {`"as_of"`, `"sch\u0065ma":"ops-board.block_records.v1","as_of"`},
		"duplicate_key_proposal":    {`"wrong_block_at":null`, `"wrong_block_at":null,"wrong_block_at":null`},
		"duplicate_key_execution":   {`"result"`, `"result":"failed","result"`},
		"duplicate_key_gateway":     {`"name"`, `"name":"edge","name"`},
		"duplicate_key_rule":        {`"cidr"`, `"cidr":"192.0.2.1/32","cidr"`},
		"result":                    {`"applied"`, `"done"`},
		"gateway_name":              {`"local-envoy"`, `"Local Envoy"`},
		"duplicate_gateway":         {gateway, gateway + "," + gateway},
		"cidr":                      {`"203.0.113.7/32"`, `"203.0.113.7"`},
		"trailing":                  {`]}]}`, `]}]}{}`},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(oneRecord, edit[0]) {
				t.Fatalf("없는 문자열: %q", edit[0])
			}
			_, err := Load(strings.NewReader(strings.Replace(oneRecord, edit[0], edit[1], 1)))
			if !errors.Is(err, ErrBadRecords) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestLoadRecordsSizeLimit(t *testing.T) {
	pad := func(size int) string { return oneRecord + strings.Repeat(" ", size-len(oneRecord)) }
	if _, err := Load(strings.NewReader(pad(maxRecords))); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(strings.NewReader(pad(maxRecords + 1))); !errors.Is(err, ErrBadRecords) {
		t.Fatalf("err = %v", err)
	}
}

func TestGatewayNameMatchesRules(t *testing.T) {
	if gatewayName.String() != rules.GatewayName.String() {
		t.Fatalf("%s != %s", gatewayName, rules.GatewayName)
	}
}

func fixture(t *testing.T) Records {
	t.Helper()
	f, err := os.Open("testdata/records.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
