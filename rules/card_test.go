package rules

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoadCardRepoFile(t *testing.T) {
	b, err := os.ReadFile("card.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadCard(strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "alert-card" || len(c.Version) != 16 || c.Range != 3*time.Hour || c.Step != 5*time.Minute ||
		c.CompareOffset != 168*time.Hour || c.DeployLookback != 24*time.Hour || c.SampleTraces != 3 || len(c.Targets) != 2 {
		t.Fatalf("%+v", c)
	}
	latency, errs := c.Targets[0], c.Targets[1]
	if latency.SLO != "demo-shop-latency" || latency.Trace.MinMS != 1000 || latency.Trace.Status != "" ||
		errs.SLO != "demo-shop-errors" || errs.Trace.MinMS != 0 || errs.Trace.Status != "error" ||
		latency.Namespace != "demo" || latency.Deployment != "demo-shop" {
		t.Errorf("%+v", c.Targets)
	}
}

func TestLoadCardRejects(t *testing.T) {
	const good = `schema: ops-board.card_rule.v1
id: alert-card
range: 3h
step: 5m
compare_offset: 168h
deploy_lookback: 24h
sample_traces: 3
targets:
  - {slo: a, trace: {min_ms: 1}, namespace: n, deployment: d}
  - {slo: b, trace: {status: error}}
`
	if _, err := LoadCard(strings.NewReader(good)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"schema":           {"card_rule.v1", "card_rule.v2"},
		"unknown_field":    {"sample_traces: 3", "sample_traces: 3\nextra: 1"},
		"id":               {"id: alert-card", "id: A"},
		"too_many_points":  {"step: 5m", "step: 21s"},
		"step_over_range":  {"step: 5m", "step: 4h"},
		"zero_step":        {"step: 5m", "step: 0s"},
		"fraction_step":    {"step: 5m", "step: 1500ms"},
		"no_compare":       {"compare_offset: 168h", "compare_offset: 0s"},
		"no_lookback":      {"deploy_lookback: 24h", "deploy_lookback: -1h"},
		"no_samples":       {"sample_traces: 3", "sample_traces: 0"},
		"too_many_samples": {"sample_traces: 3", "sample_traces: 21"},
		"duplicate_slo":    {"slo: b", "slo: a"},
		"bad_slo":          {"slo: b", "slo: B"},
		"both_conditions":  {"status: error", "status: error, min_ms: 5"},
		"no_condition":     {"{status: error}", "{}"},
		"bad_status":       {"status: error", "status: ok"},
		"negative_min_ms":  {"{status: error}", "{status: error, min_ms: -1}"},
		"namespace_only":   {"namespace: n, deployment: d", "namespace: n"},
		"deployment_only":  {"namespace: n, deployment: d", "deployment: d"},
		"no_targets":       {"targets:\n  - {slo: a, trace: {min_ms: 1}, namespace: n, deployment: d}\n  - {slo: b, trace: {status: error}}", "targets: []"},
	} {
		t.Run(name, func(t *testing.T) {
			bad := strings.Replace(good, c[0], c[1], 1)
			if bad == good {
				t.Fatal("바뀐 것이 없음")
			}
			if _, err := LoadCard(strings.NewReader(bad)); !errors.Is(err, ErrBadRule) {
				t.Errorf("err = %v", err)
			}
		})
	}
}
