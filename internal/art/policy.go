package art

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

func ParseProviders(raw string, present bool, defaults []string) ([]string, error) {
	names := defaults
	if present {
		names = nil
		if json.Unmarshal([]byte(raw), &names) != nil || names == nil {
			return nil, errors.New("invalid artwork provider list")
		}
	}
	for _, name := range names {
		if name != NativeProvider && catalogs[name] == nil {
			return nil, errors.New("invalid artwork provider name")
		}
	}
	return slices.Clone(names), nil
}

type Policy string

func ConfiguredPolicy(raw string, present bool) Policy {
	var names []string
	if !present {
		for _, provider := range DefaultProviders {
			names = append(names, provider.Name)
		}
		return Policy(strings.Join(names, ","))
	}
	if json.Unmarshal([]byte(raw), &names) != nil {
		return ""
	}
	for _, name := range names {
		switch name {
		case "coverartarchive", "itunes":
		default:
			return ""
		}
	}
	return Policy(strings.Join(names, ","))
}

func (p Policy) Resolve(m Meta, get Getter) string {
	if p == "" {
		return ""
	}
	var cfg []ProviderConfig
	for name := range strings.SplitSeq(string(p), ",") {
		cfg = append(cfg, ProviderConfig{Name: name})
	}
	image, _ := Chain(Build(cfg), m, get)
	return image
}
