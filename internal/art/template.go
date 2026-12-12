package art

import (
	"errors"

	"atrophy/navirpc/internal/cardurl"
)

func init() {
	register("template", func(s map[string]string) (legacyProvider, error) {
		t := Template{Pattern: s["pattern"]}
		if _, ok := t.Reference(Meta{RGID: "group", AlbumID: "release", Artist: "artist", Album: "album"}); !ok {
			return nil, errors.New("invalid artwork URL pattern")
		}
		return t, nil
	})
}

// a user-supplied url pattern with {rgid} {albumid} {artist} {album} placeholders.
// resolves only when every placeholder it uses has a value.
type Template struct{ Pattern string }

func (t Template) Resolve(m Meta, _ Getter) (string, bool) {
	return t.Reference(m)
}

func (t Template) Reference(m Meta) (string, bool) {
	return cardurl.RenderHTTPS(t.Pattern, map[string]string{
		"rgid": m.RGID, "albumid": m.AlbumID, "artist": m.Artist, "album": m.Album,
	})
}
