package art

import "testing"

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
	if _, ok := ps[0].(CAA); !ok {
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
	if _, ok := ps[0].(CAA); !ok {
		t.Fatalf("caa leads the default chain: %T", ps[0])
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
