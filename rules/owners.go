package rules

// 캐시 접두사를 저장소에 잇는 대응 파일이다. 계약은 docs/design/v0.1.md의 #6 절에 있다.

import (
	"fmt"
	"io"

	"go.yaml.in/yaml/v4"
)

const ownersSchema = "ops-board.cache_owners.v1"

// Owner는 (서비스, 접두사)를 맡는 저장소와 경로다.
type Owner struct {
	Service    string `yaml:"service"`
	KeyPrefix  string `yaml:"key_prefix"`
	Repository string `yaml:"repository"`
	Path       string `yaml:"path"`
}

// Owners는 대응 파일의 내용이다. LoadOwners로 만든다.
type Owners struct {
	byKey map[[2]string]Owner
}

// LoadOwners는 YAML 문서 하나를 읽는다. 모르는 필드, 빈 값, 같은 (service, key_prefix) 두 줄은 ErrBadOwners다.
func LoadOwners(r io.Reader) (Owners, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Owners{}, fmt.Errorf("rules: 대응 파일 읽기: %w", err)
	}
	var f struct {
		Schema string  `yaml:"schema"`
		Owners []Owner `yaml:"owners"`
	}
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return Owners{}, fmt.Errorf("%w: %w", ErrBadOwners, err)
	}
	if f.Schema != ownersSchema {
		return Owners{}, fmt.Errorf("%w: schema %q", ErrBadOwners, f.Schema)
	}
	o := Owners{byKey: map[[2]string]Owner{}}
	for i, w := range f.Owners {
		if w.Service == "" || w.KeyPrefix == "" || w.Repository == "" || w.Path == "" {
			return Owners{}, fmt.Errorf("%w: owners[%d]에 빈 값", ErrBadOwners, i)
		}
		key := [2]string{w.Service, w.KeyPrefix}
		if _, dup := o.byKey[key]; dup {
			return Owners{}, fmt.Errorf("%w: owners[%d]가 앞 줄과 같은 (service, key_prefix)", ErrBadOwners, i)
		}
		o.byKey[key] = w
	}
	return o, nil
}

// Find는 (service, key_prefix)가 정확히 같은 줄을 찾는다.
func (o Owners) Find(service, keyPrefix string) (Owner, bool) {
	w, ok := o.byKey[[2]string{service, keyPrefix}]
	return w, ok
}
