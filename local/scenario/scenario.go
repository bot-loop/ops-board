// Package scenario는 local/demo와 local/load가 함께 읽는 지연 시나리오다.
package scenario

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	maxMS    = 60000
	maxCalls = 100
)

var methods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true,
	http.MethodPut: true, http.MethodPatch: true, http.MethodDelete: true,
	http.MethodOptions: true,
}

// Endpoint의 Method, Route는 http.ServeMux 패턴이 된다.
type Endpoint struct {
	Method string `yaml:"method"`
	Route  string `yaml:"route"`
	SelfMS int    `yaml:"self_ms"` // 0 이상 60000 이하
	Calls  *Calls `yaml:"calls"`
	Cache  *Cache `yaml:"cache"`
}

// Calls는 엔드포인트가 다른 서비스를 부르는 흉내다.
type Calls struct {
	Peer     string `yaml:"peer"`     // server.address
	Name     string `yaml:"name"`     // span 이름
	Count    int    `yaml:"count"`    // 1 이상 100 이하
	EachMS   int    `yaml:"each_ms"`  // 0 이상 60000 이하
	Parallel bool   `yaml:"parallel"` // true면 한꺼번에 시작
}

// Cache는 캐시 조회의 흉내다.
type Cache struct {
	KeyPrefix string `yaml:"key_prefix"`
	MissEvery int    `yaml:"miss_every"` // N번째 요청마다 미스. 1 이상
	HitMS     int    `yaml:"hit_ms"`
	MissMS    int    `yaml:"miss_ms"`
}

// Scenario는 데모 서비스 하나의 엔드포인트 목록이다.
type Scenario struct {
	Service   string     `yaml:"service"`
	Endpoints []Endpoint `yaml:"endpoints"`
}

// Load는 YAML 문서 하나를 읽는다. 모르는 필드와 같은 키 두 번은 오류다.
func Load(r io.Reader) (Scenario, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Scenario{}, fmt.Errorf("scenario: 읽기: %w", err)
	}
	var s Scenario
	if err := yaml.Load(data, &s, yaml.WithKnownFields()); err != nil {
		return Scenario{}, fmt.Errorf("scenario: 해석: %w", err)
	}
	if err := s.validate(); err != nil {
		return Scenario{}, fmt.Errorf("scenario: %w", err)
	}
	return s, nil
}

func (s Scenario) validate() error {
	if s.Service == "" {
		return errors.New("service가 비어 있음")
	}
	if len(s.Endpoints) == 0 {
		return errors.New("endpoints가 비어 있음")
	}
	// ServeMux는 잘못된 패턴과 서로 겹치는 패턴에서 panic을 낸다. 여기서 오류로 바꾼다.
	mux := http.NewServeMux()
	for _, e := range s.Endpoints {
		if err := e.validate(); err != nil {
			return fmt.Errorf("%s %s: %w", e.Method, e.Route, err)
		}
		if err := register(mux, e.Method+" "+e.Route); err != nil {
			return err
		}
	}
	return nil
}

func register(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("라우트 패턴 %q: %v", pattern, r)
		}
	}()
	mux.Handle(pattern, http.NotFoundHandler())
	return nil
}

func (e Endpoint) validate() error {
	if !methods[e.Method] {
		return errors.New("지원하지 않는 method")
	}
	if !strings.HasPrefix(e.Route, "/") {
		return errors.New("route는 /로 시작해야 함")
	}
	if err := inRange("self_ms", e.SelfMS, 0, maxMS); err != nil {
		return err
	}
	if c := e.Calls; c != nil {
		if c.Peer == "" || c.Name == "" {
			return errors.New("calls.peer와 calls.name이 필요함")
		}
		if err := inRange("calls.count", c.Count, 1, maxCalls); err != nil {
			return err
		}
		if err := inRange("calls.each_ms", c.EachMS, 0, maxMS); err != nil {
			return err
		}
	}
	if c := e.Cache; c != nil {
		if c.KeyPrefix == "" {
			return errors.New("cache.key_prefix가 필요함")
		}
		if c.MissEvery < 1 {
			return errors.New("cache.miss_every는 1 이상이어야 함")
		}
		if err := inRange("cache.hit_ms", c.HitMS, 0, maxMS); err != nil {
			return err
		}
		if err := inRange("cache.miss_ms", c.MissMS, 0, maxMS); err != nil {
			return err
		}
	}
	return nil
}

func inRange(name string, v, lo, hi int) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s는 %d 이상 %d 이하여야 함: %d", name, lo, hi, v)
	}
	return nil
}

// CheckLoopback은 호스트가 127.0.0.1이고 포트가 있는 주소만 통과시킨다.
func CheckLoopback(hostport string) error {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return fmt.Errorf("scenario: 주소 %q: %w", hostport, err)
	}
	if host != "127.0.0.1" {
		return fmt.Errorf("scenario: 주소 %q: 호스트는 127.0.0.1만 허용", hostport)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("scenario: 주소 %q: 포트 번호가 필요함", hostport)
	}
	return nil
}
