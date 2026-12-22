package candidate

import (
	"testing"

	"github.com/bot-loop/ops-board/sketch"
)

func TestFingerprintGolden(t *testing.T) {
	got := Fingerprint("slow-p50", sketch.Key{Service: "orders", Method: "GET", Route: "/orders/{id}"})
	if got != "66e44573df2176cdc89f770f86112709c429a0d3db28e5e9337ea5403fa373a2" {
		t.Errorf("fingerprint = %s", got)
	}
}

func TestFingerprintSeparatesFields(t *testing.T) {
	base := Fingerprint("rule", sketch.Key{Service: "ab", Method: "c", Route: "d"})
	for name, got := range map[string]string{
		"service_method": Fingerprint("rule", sketch.Key{Service: "a", Method: "bc", Route: "d"}),
		"method_route":   Fingerprint("rule", sketch.Key{Service: "ab", Method: "cd", Route: ""}),
		"rule_service":   Fingerprint("rulea", sketch.Key{Service: "b", Method: "c", Route: "d"}),
	} {
		if got == base {
			t.Errorf("%s: 경계가 겹침", name)
		}
	}
}
