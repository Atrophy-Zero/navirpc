package discord

import (
	"encoding/json"
	"strings"
	"testing"

	"atrophy/navirpc/internal/presence"
)

func TestToWire_OmitsEmptySections(t *testing.T) {
	b, _ := json.Marshal(toWire(presence.Activity{Type: 2, Name: "Saosin", Platform: "desktop"}, "app1"))
	s := string(b)
	if strings.Contains(s, "timestamps") || strings.Contains(s, "assets") || strings.Contains(s, "buttons") {
		t.Fatalf("empty sections omitted: %s", s)
	}
	if !strings.Contains(s, `"application_id":"app1"`) {
		t.Fatalf("client id rides as application_id: %s", s)
	}
}

func TestToWire_FiltersHalfEmptyButtons(t *testing.T) {
	wa := toWire(presence.Activity{Buttons: []presence.Button{{Label: "View", URL: "https://x"}, {Label: "", URL: "https://y"}, {Label: "z", URL: ""}}}, "")
	if len(wa.Buttons) != 1 || wa.Buttons[0].Label != "View" {
		t.Fatalf("half-empty buttons dropped: %+v", wa.Buttons)
	}
}

func TestToWire_CarriesTheAssets(t *testing.T) {
	wa := toWire(presence.Activity{
		LargeImage: "https://cover", LargeText: "the album",
		SmallImage: "https://icon", SmallText: "navidrome",
	}, "")
	if wa.Assets == nil || wa.Assets.LargeImage != "https://cover" || wa.Assets.SmallText != "navidrome" {
		t.Fatalf("assets populated: %+v", wa.Assets)
	}
}

func TestToWire_TimestampsWhenEitherSet(t *testing.T) {
	wa := toWire(presence.Activity{Start: 100}, "")
	if wa.Timestamps == nil || wa.Timestamps.Start != 100 {
		t.Fatalf("start alone still timestamps: %+v", wa.Timestamps)
	}
}

func TestRenderCard_DefaultWire(t *testing.T) {
	track := presence.Track{Title: "Deep Down", Artist: "Saosin", Album: "In Search of Solid Ground"}
	card := presence.RenderCard(track, presence.Look{}.Prefs(), 970_000, 1_060_000, "")
	assertWireCard(t, card, `{"type":2,"name":"Saosin","platform":"desktop","application_id":"app1","details":"Deep Down","state":"In Search of Solid Ground","timestamps":{"start":970000,"end":1060000}}`)
}

func TestRenderCard_OptionalWire(t *testing.T) {
	p := presence.Prefs{
		Header: "{artist}", DetailsURL: "https://music.test/details",
		SmallImage: "https://icon.test/fixed.png", SmallText: "{track}",
		Buttons: []presence.Button{
			{Label: "bad", URL: "https://{track}/"},
			{Label: "one", URL: "https://music.test/{track}"},
			{Label: "two", URL: "http://music.test/two"},
			{Label: "third", URL: "https://music.test/third"},
		},
	}
	card := presence.RenderCard(presence.Track{Title: "A/B"}, p, 970_000, 0, "fallback_asset")
	assertWireCard(t, card, `{"type":2,"name":"A/B","platform":"desktop","application_id":"app1","timestamps":{"start":970000},"assets":{"large_image":"fallback_asset","small_image":"https://icon.test/fixed.png","small_text":"A/B"},"buttons":[{"label":"one","url":"https://music.test/A%2FB"},{"label":"two","url":"http://music.test/two"}]}`)
}

func TestRenderCard_OmitsHoverWithoutImage(t *testing.T) {
	p := presence.Prefs{SmallImage: "http://icon.test/fixed.png", SmallText: "small", LargeText: "large"}
	card := presence.RenderCard(presence.Track{}, p, 0, 0, "")
	assertWireCard(t, card, `{"type":2,"name":"Music","platform":"desktop","application_id":"app1"}`)
}

func assertWireCard(t *testing.T, card presence.Activity, want string) {
	t.Helper()
	b, err := json.Marshal(toWire(card, "app1"))
	if err != nil || string(b) != want {
		t.Fatalf("wire card: %s, %v", b, err)
	}
}
