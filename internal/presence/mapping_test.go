package presence

import (
	"strings"
	"testing"
)

func TestMap_Templates(t *testing.T) {
	tk := Track{Title: "Hang 'Em High", Artist: "My Chemical Romance", AlbumArtist: "MCR", Album: "Three Cheers", DurationMs: 200000}

	a, _ := MapReport(Report{Track: tk, AtMs: 100000, PositionMs: 30000},
		Prefs{Header: "{artist}", Details: "{track}", State: "{album}"})
	if a.Name != "My Chemical Romance" || a.Details != "Hang 'Em High" || a.State != "Three Cheers" {
		t.Fatalf("default templates: %+v", a)
	}
	if a.Type != 2 || a.Platform != "desktop" {
		t.Fatalf("activity shape: %+v", a)
	}
	if a.Start != 100000-30000 || a.End != a.Start+200000 {
		t.Fatalf("timestamps anchor to position: start=%d end=%d", a.Start, a.End)
	}

	a, _ = MapReport(Report{Track: tk, AtMs: 100000},
		Prefs{Header: "{artist} - {album}", Details: "{track}", State: "{albumartist}"})
	if a.Name != "My Chemical Romance - Three Cheers" || a.State != "MCR" {
		t.Fatalf("custom template interpolation: %+v", a)
	}
}

func TestMap_TypeAndStatusDisplay(t *testing.T) {
	types := map[string]int{"": 2, "listening": 2, "playing": 0, "streaming": 1, "watching": 3, "competing": 5, "bogus": 2}
	for kind, want := range types {
		if a, _ := MapReport(Report{AtMs: 1000}, Prefs{Type: kind}); a.Type != want {
			t.Errorf("type %q: %d", kind, a.Type)
		}
	}
	lines := map[string]int{"": 0, "name": 0, "state": 1, "details": 2, "bogus": 0}
	for line, want := range lines {
		if a, _ := MapReport(Report{AtMs: 1000}, Prefs{StatusDisplayType: line}); a.StatusDisplayType != want {
			t.Errorf("status_display_type %q: %d", line, a.StatusDisplayType)
		}
	}
}

func TestMap_URLsAndButtonsTemplate(t *testing.T) {
	tk := Track{Album: "Revenge", AlbumID: "al1", RGID: "rg1", Artist: "MCR"}
	a, _ := MapReport(Report{Track: tk, AtMs: 1000}, Prefs{
		DetailsURL: "https://nav/album/{albumid}",
		StateURL:   "https://mb/{rgid}",
		LargeText:  "{album}",
		SmallImage: "https://icon/{rgid}.png",
		SmallText:  "{artist}",
		Buttons: []Button{
			{Label: "Open {album}", URL: "https://nav/album/{albumid}"},
			{Label: "Static", URL: "https://example.com"},
		},
	})
	if a.DetailsURL != "https://nav/album/al1" || a.StateURL != "https://mb/rg1" {
		t.Fatalf("url templating: details=%q state=%q", a.DetailsURL, a.StateURL)
	}
	if a.LargeText != "Revenge" || a.SmallImage != "https://icon/rg1.png" || a.SmallText != "MCR" {
		t.Fatalf("asset templates: %+v", a)
	}
	if len(a.Buttons) != 2 || a.Buttons[0].Label != "Open Revenge" || a.Buttons[0].URL != "https://nav/album/al1" {
		t.Fatalf("button templating: %+v", a.Buttons)
	}
	if a.Buttons[1].URL != "https://example.com" {
		t.Fatalf("static button passthrough: %+v", a.Buttons[1])
	}
}

func TestClock_MapReport(t *testing.T) {
	r := Report{AtMs: 1_000_000, PositionMs: 60_000, Rate: 2, Track: Track{Title: "Track", DurationMs: 180_000}}
	prefs := Prefs{Details: "{track}"}
	a, ok := MapReport(r, prefs)
	if !ok || a.Details != "Track" || a.Start != 970_000 || a.End != 1_060_000 {
		t.Fatalf("mapped report: %+v, ok=%v", a, ok)
	}
	r.Track.DurationMs = 0
	a, ok = MapReport(r, prefs)
	if !ok || a.Start != 970_000 || a.End != 0 {
		t.Fatalf("mapped stream: %+v, ok=%v", a, ok)
	}
	r.AtMs = 0
	if a, ok := MapReport(r, prefs); ok {
		t.Fatalf("mapped missing source time: %+v", a)
	}
}

func TestRenderCard_HeaderFallbackAndBlankLine(t *testing.T) {
	look, ok := ParseLook(`{"header":"","details":"","details_url":"https://music.test/details"}`)
	if !ok {
		t.Fatal("invalid look fixture")
	}
	p := look.Prefs()
	for _, tt := range []struct {
		track Track
		name  string
	}{
		{Track{Artist: "Air", AlbumArtist: "Air & Co", Title: "Track"}, "Air"},
		{Track{Artist: " ", AlbumArtist: "Air & Co", Title: "Track"}, "Air & Co"},
		{Track{Title: "Track"}, "Track"},
		{Track{}, "Music"},
	} {
		a := RenderCard(tt.track, p, 1_000, 0, "")
		if a.Name != tt.name || a.Details != "" || a.DetailsURL != "" {
			t.Errorf("header or blank line: %+v", a)
		}
	}
}

func TestRenderCard_BoundsExpandedFields(t *testing.T) {
	track := Track{Title: strings.Repeat("a", 127) + "🎵b", Album: strings.Repeat("🎵", 17)}
	image := "https://img.test/" + strings.Repeat("a", 256)
	p := Prefs{
		Header: "{track}", Details: "{track}", DetailsURL: "https://music.test/" + strings.Repeat("a", 256),
		State: "{track}", LargeText: "{track}", SmallText: "{track}", SmallImage: image,
		Buttons: []Button{{Label: "{album}", URL: "https://music.test"}},
	}
	a := RenderCard(track, p, 1_000, 2_000, image)
	want := strings.Repeat("a", 127)
	if a.Name != want || a.Details != want || a.State != want || a.LargeText != want || a.SmallText != want {
		t.Fatalf("text limit: %+v", a)
	}
	if a.DetailsURL != "" || a.LargeImage != image || a.SmallImage != image ||
		len(a.Buttons) != 1 || a.Buttons[0].Label != strings.Repeat("🎵", 16) {
		t.Fatalf("reference or label limit: %+v", a)
	}
}

func TestRenderCard_ComparatorSeesLinksAndArt(t *testing.T) {
	track := Track{Title: "Blue"}
	p := Prefs{Details: "{track}", DetailsURL: "https://music.test/one"}
	a := RenderCard(track, p, 10_000, 20_000, "fallback")
	b := RenderCard(track, p, 10_001, 20_001, "fallback")
	b.Buttons = []Button{}
	if !sameCard(&a, b) {
		t.Fatal("clock drift or empty buttons changed the card")
	}
	p.DetailsURL = "https://music.test/two"
	if sameCard(&a, RenderCard(track, p, 10_000, 20_000, "fallback")) {
		t.Fatal("link edit disappeared")
	}
	p.DetailsURL = "https://music.test/one"
	if sameCard(&a, RenderCard(track, p, 10_000, 20_000, "cover")) ||
		sameCard(&a, RenderCard(track, p, 10_000, 0, "fallback")) {
		t.Fatal("cover or end change disappeared")
	}
}
