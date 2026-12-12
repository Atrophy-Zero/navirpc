package art

import (
	"slices"
	"testing"
)

func TestBuild(t *testing.T) {
	ps := Build([]ProviderConfig{
		{Name: "coverartarchive"},
		{Name: "template", Settings: map[string]string{"pattern": "https://x/{rgid}.jpg"}},
		{Name: "nope"},     // unknown, skipped
		{Name: "template"}, // missing pattern, factory rejects it, skipped
	})
	if len(ps) != 2 {
		t.Fatalf("want 2 built providers, got %d", len(ps))
	}
	if _, ok := ps[0].(legacyCAA); !ok {
		t.Fatalf("first provider should be CAA, got %T", ps[0])
	}
	if _, ok := ps[1].(Template); !ok {
		t.Fatalf("second provider should be Template, got %T", ps[1])
	}
}

func TestDefaultProviders_BuildWhole(t *testing.T) {
	ps := Build(DefaultProviders)
	if len(ps) != 2 {
		t.Fatalf("default chain builds whole: %d providers", len(ps))
	}
	if _, ok := ps[0].(legacyCAA); !ok {
		t.Fatalf("caa leads the default chain: %T", ps[0])
	}
}

func TestBuild_RejectsBadTemplateStructure(t *testing.T) {
	for _, pattern := range []string{"https://{artist}/cover", "http://example.test/{album}", "https://example.test/{albumartist}"} {
		if got := Build([]ProviderConfig{{Name: "template", Settings: map[string]string{"pattern": pattern}}}); len(got) != 0 {
			t.Errorf("accepted template %q", pattern)
		}
	}
}

func TestConfiguredPolicy_OnlyAbsentDefaults(t *testing.T) {
	for _, raw := range []string{"", "[]", "null", `["itunes",false]`, `["unknown"]`} {
		if got := ConfiguredPolicy(raw, true); got != "" {
			t.Fatalf("disabled art config %q: %q", raw, got)
		}
	}
	if got := ConfiguredPolicy("", false); got != "coverartarchive,itunes" {
		t.Fatalf("absent art config: %q", got)
	}
}

func TestParseProviders_OnlyAbsentDefaults(t *testing.T) {
	defaults := []string{"coverartarchive"}
	if got, err := ParseProviders("", false, defaults); err != nil || !slices.Equal(got, defaults) {
		t.Fatalf("defaults: %v, %v", got, err)
	}
	if got, err := ParseProviders("[]", true, defaults); err != nil || len(got) != 0 {
		t.Fatalf("empty policy: %v, %v", got, err)
	}
	if got, err := ParseProviders(`["lastfm","navidrome","itunes"]`, true, defaults); err != nil ||
		!slices.Equal(got, []string{"lastfm", "navidrome", "itunes"}) {
		t.Fatalf("explicit order: %v, %v", got, err)
	}
	for _, raw := range []string{"", "null", `["itunes",`, `["itunes",42]`, `["itunes",null]`, `["itunes","secret"]`} {
		if got, err := ParseProviders(raw, true, defaults); len(got) != 0 || err == nil ||
			(err.Error() != "invalid artwork provider list" && err.Error() != "invalid artwork provider name") {
			t.Fatalf("invalid policy: %v, %v", got, err)
		}
	}
}
