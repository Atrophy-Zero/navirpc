package art

import (
	"slices"
	"testing"
)

func TestTemplate(t *testing.T) {
	tp, err := NewTemplate("https://art/{albumid}.jpg?q={artist}")
	if err != nil {
		t.Fatal(err)
	}
	if url, ok := tp.Reference(Meta{AlbumID: "x/y", Artist: "a&b"}); !ok || url != "https://art/x%2Fy.jpg?q=a%26b" {
		t.Fatalf("template: ok=%v url=%q", ok, url)
	}
	if _, ok := tp.Reference(Meta{AlbumID: "x/y"}); ok {
		t.Fatal("template should miss when a used placeholder has no value")
	}
	for _, pattern := range []string{"https://{artist}/cover", "http://example.test/{album}", "https://example.test/{albumartist}"} {
		if _, err := NewTemplate(pattern); err == nil {
			t.Errorf("accepted template %q", pattern)
		}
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
