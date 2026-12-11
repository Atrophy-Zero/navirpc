package auth

import (
	"maps"
	"testing"
)

func TestParseBindings_Membership(t *testing.T) {
	for _, tc := range []struct {
		name     string
		raw      string
		members  map[string]bool
		active   map[string]Binding
		complete bool
	}{
		{name: "missing"},
		{name: "null", raw: `null`},
		{name: "wrong shape", raw: `{}`},
		{name: "broken array", raw: `[{"username":"ignore","token":"seed"},`},
		{name: "empty array", raw: `[]`, complete: true},
		{
			name:    "unnamed row",
			raw:     `[{"username":3},{"username":"u","token":"seed"}]`,
			members: map[string]bool{"u": true},
			active:  map[string]Binding{"u": {Seed: "seed", ClientID: "central"}},
		},
		{
			name:     "duplicate rows",
			raw:      `[{"username":"u","token":"first"},{"username":"u","token":"next"},{"username":"u","token":"third"}]`,
			members:  map[string]bool{"u": true},
			complete: true,
		},
		{
			name:     "malformed replacement",
			raw:      `[{"username":"u","token":" {broken"},{"username":"v","token":"seed"}]`,
			members:  map[string]bool{"u": true, "v": true},
			active:   map[string]Binding{"v": {Seed: "seed", ClientID: "central"}},
			complete: true,
		},
		{
			name:     "blank issuing app",
			raw:      `[{"username":"u","token":"{\"token\":\"seed\",\"client_id\":\"  \"}"}]`,
			members:  map[string]bool{"u": true},
			complete: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseBindings(tc.raw, "central")
			if got.Complete != tc.complete || !maps.Equal(got.Members, tc.members) || !maps.Equal(got.Active, tc.active) {
				t.Fatalf("binding view: complete=%t members=%d active=%d", got.Complete, len(got.Members), len(got.Active))
			}
		})
	}
}

func TestParseBindings_KeepsIssuingAppAndUsername(t *testing.T) {
	got := ParseBindings(`[
		{"username":"u","token":"{\"token\":\"own\",\"client_id\":\"personal\"}","config":false},
		{"username":" u","token":"{\"token\":\"central\"}","config":"look"},
		{"username":"v","token":"  raw-seed  "},
		{"username":"w","token":"{\"token\":\"seed\",\"client_id\":\"\"}"}
	]`, "default")
	want := map[string]Binding{
		"u":  {Seed: "own", ClientID: "personal"},
		" u": {Seed: "central", ClientID: "default", Config: "look"},
		"v":  {Seed: "  raw-seed  ", ClientID: "default"},
		"w":  {Seed: "seed", ClientID: "default"},
	}
	if !got.Complete || !maps.Equal(got.Active, want) {
		t.Fatal("binding parser changed the app, seed or username")
	}
}
