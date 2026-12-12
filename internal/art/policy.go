package art

import (
	"encoding/json"
	"errors"
	"slices"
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
