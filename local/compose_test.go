package local_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

type service struct {
	Image       string   `yaml:"image"`
	Ports       []string `yaml:"ports"` // 긴 표기는 해석 오류가 나 검사를 피할 수 없다
	NetworkMode string   `yaml:"network_mode"`
}

func composeServices(t *testing.T) map[string]service {
	t.Helper()
	data, err := os.ReadFile("compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Services map[string]service `yaml:"services"`
	}
	if err := yaml.Load(data, &c); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"collector", "tempo", "prometheus", "grafana"} {
		if _, ok := c.Services[name]; !ok {
			t.Fatalf("서비스 %s가 없음", name)
		}
	}
	return c.Services
}

func TestComposePortsBindLoopback(t *testing.T) {
	for name, s := range composeServices(t) {
		if len(s.Ports) == 0 {
			t.Errorf("%s: ports가 없음", name)
		}
		for _, p := range s.Ports {
			if !strings.HasPrefix(p, "127.0.0.1:") {
				t.Errorf("%s: %q는 127.0.0.1에만 열어야 함", name, p)
			}
		}
		if s.NetworkMode != "" {
			t.Errorf("%s: network_mode %q는 ports 제한을 벗어남", name, s.NetworkMode)
		}
	}
}

func TestComposeImagesPinned(t *testing.T) {
	pinned := regexp.MustCompile(`^[^@]+:[^@:/]+@sha256:[0-9a-f]{64}$`)
	for name, s := range composeServices(t) {
		if !pinned.MatchString(s.Image) {
			t.Errorf("%s: %q는 태그와 다이제스트가 모두 필요함", name, s.Image)
		}
	}
}
