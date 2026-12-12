package presence

import (
	"strings"

	"atrophy/navirpc/internal/cardurl"
)

type Track struct {
	Title       string
	Artist      string
	AlbumArtist string
	Album       string
	RGID        string // musicbrainz release-group id
	AlbumID     string // musicbrainz release id
	DurationMs  int64
}

type Button struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

type Activity struct {
	Type              int
	Name              string
	Platform          string
	Details           string
	DetailsURL        string
	State             string
	StateURL          string
	StatusDisplayType int
	Start             int64
	End               int64
	LargeImage        string
	LargeText         string
	SmallImage        string
	SmallText         string
	Buttons           []Button
}

// every text field is a template with {artist} {albumartist} {album} {track} placeholders,
// url fields also take {albumid} {rgid}. Type and StatusDisplayType map a keyword to an int.
type Prefs struct {
	Type              string
	Header            string
	Details           string
	State             string
	DetailsURL        string
	StateURL          string
	StatusDisplayType string
	LargeText         string
	SmallImage        string
	SmallText         string
	Buttons           []Button
}

// MapReport returns false for an invalid clock. The caller still decides whether the play is eligible
func MapReport(r Report, prefs Prefs) (Activity, bool) {
	start, end, _, ok := playClock(r)
	if !ok {
		return Activity{}, false
	}
	return mapActivity(r.Track, prefs, start, end), true
}

func mapActivity(t Track, prefs Prefs, start, end int64) Activity {
	a := Activity{
		Type:              activityType(prefs.Type),
		Name:              render(prefs.Header, t),
		Platform:          "desktop",
		Details:           render(prefs.Details, t),
		DetailsURL:        render(prefs.DetailsURL, t),
		State:             render(prefs.State, t),
		StateURL:          render(prefs.StateURL, t),
		StatusDisplayType: statusDisplayType(prefs.StatusDisplayType),
		Start:             start,
		End:               end,
		LargeText:         render(prefs.LargeText, t),
		SmallImage:        render(prefs.SmallImage, t),
		SmallText:         render(prefs.SmallText, t),
	}
	for _, b := range prefs.Buttons {
		a.Buttons = append(a.Buttons, Button{Label: render(b.Label, t), URL: render(b.URL, t)})
	}
	return a
}

func RenderCard(t Track, p Prefs, start, end int64, image string) Activity {
	const textLimit, labelLimit, linkLimit = 128, 32, 256
	values := linkValues(t)
	text := func(pattern string) string { return bounded(render(pattern, t), textLimit) }
	link := func(pattern string) string {
		s, ok := cardurl.Render(pattern, values)
		if !ok || len(s) > linkLimit {
			return ""
		}
		return s
	}
	name := "Music"
	for _, s := range []string{render(p.Header, t), t.Artist, t.AlbumArtist, t.Title} {
		if s = strings.TrimSpace(s); s != "" {
			name = bounded(s, textLimit)
			break
		}
	}
	// the caller may already have a qualified app asset key, leave it alone
	a := Activity{
		Type: activityType(p.Type), Name: name, Platform: "desktop",
		Details: text(p.Details), State: text(p.State), StatusDisplayType: statusDisplayType(p.StatusDisplayType),
		Start: start, End: end, LargeImage: image,
	}
	if strings.TrimSpace(a.Details) != "" {
		a.DetailsURL = link(p.DetailsURL)
	}
	if strings.TrimSpace(a.State) != "" {
		a.StateURL = link(p.StateURL)
	}
	if image != "" {
		a.LargeText = text(p.LargeText)
	}
	if s, ok := cardurl.RenderHTTPS(p.SmallImage, values); ok {
		a.SmallImage, a.SmallText = s, text(p.SmallText)
	}
	for _, b := range p.Buttons {
		label := bounded(strings.TrimSpace(render(b.Label, t)), labelLimit)
		if label == "" {
			continue
		}
		if u := link(b.URL); u != "" {
			a.Buttons = append(a.Buttons, Button{Label: label, URL: u})
			if len(a.Buttons) == 2 {
				break
			}
		}
	}
	return a
}

func bounded(s string, limit int) string {
	s = strings.ToValidUTF8(s, "�")
	for i, r := range s {
		cost := 1
		if r > 0xffff {
			cost = 2
		}
		if limit < cost {
			return s[:i]
		}
		limit -= cost
	}
	return s
}

func render(tmpl string, t Track) string {
	return strings.NewReplacer(
		"{artist}", t.Artist,
		"{albumartist}", t.AlbumArtist,
		"{album}", t.Album,
		"{track}", t.Title,
		"{albumid}", t.AlbumID,
		"{rgid}", t.RGID,
	).Replace(tmpl)
}

func linkValues(t Track) map[string]string {
	return map[string]string{
		"track": t.Title, "artist": t.Artist, "albumartist": t.AlbumArtist,
		"album": t.Album, "albumid": t.AlbumID, "rgid": t.RGID,
	}
}

func activityType(kind string) int {
	switch kind {
	case "playing":
		return 0
	case "streaming":
		return 1
	case "watching":
		return 3
	case "competing":
		return 5
	default:
		return 2 // listening
	}
}

func statusDisplayType(line string) int {
	switch line {
	case "state":
		return 1
	case "details":
		return 2
	default:
		return 0 // name
	}
}
