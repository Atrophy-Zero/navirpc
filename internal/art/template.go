package art

import (
	"errors"

	"atrophy/navirpc/internal/cardurl"
)

type Template struct{ pattern string }

func NewTemplate(pattern string) (Template, error) {
	t := Template{pattern}
	if _, ok := t.Reference(Meta{RGID: "group", AlbumID: "release", Artist: "artist", Album: "album"}); !ok {
		return Template{}, errors.New("invalid artwork URL pattern")
	}
	return t, nil
}

func (t Template) Reference(m Meta) (string, bool) {
	return cardurl.RenderHTTPS(t.pattern, map[string]string{
		"rgid": m.RGID, "albumid": m.AlbumID, "artist": m.Artist, "album": m.Album,
	})
}
