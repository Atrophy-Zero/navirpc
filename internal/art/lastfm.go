package art

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var lastFMImagePath = regexp.MustCompile(`^/i/u/(?:ar[0-9]+|[0-9]+x[0-9]+|34s|64s|174s)/[0-9a-fA-F]{32}\.(?:jpg|png)$`)

func init() {
	registerCatalog("lastfm", prepareLastFM)
}

func prepareLastFM(m Meta, in CatalogInputs) CatalogRequest {
	if strings.TrimSpace(in.LastFMKey) == "" {
		return CatalogRequest{unavailable: true}
	}
	artist, album, ok := albumQuery(m)
	if !ok {
		return CatalogRequest{}
	}
	q := url.Values{"method": {"album.getInfo"}, "format": {"json"}, "artist": {artist}, "album": {album}, "api_key": {in.LastFMKey}}
	return catalogRequest("lastfm", []string{artist, album, q.Get("method"), q.Get("format")}, func(fetch Fetch) Result {
		r, err := fetch(http.MethodGet, "https://ws.audioscrobbler.com/2.0/?"+q.Encode())
		if err != nil {
			return Result{State: Temporary}
		}
		if r.Status == http.StatusTooManyRequests {
			return r.temporary()
		}
		var page struct {
			Error json.RawMessage `json:"error"`
			Album *struct {
				Artist string            `json:"artist"`
				Name   string            `json:"name"`
				Images []json.RawMessage `json:"image"`
			} `json:"album"`
		}
		if json.Unmarshal(r.Body, &page) != nil {
			return r.temporary()
		}
		if len(page.Error) != 0 {
			var code int
			if json.Unmarshal(page.Error, &code) == nil && (code == 10 || code == 26) {
				// dont make a bad keys replacement wait on an album
				return Result{State: Temporary, playLocal: true}
			}
		}
		// last.fm will happily send an API error with HTTP 200, even code 6 tells us fuck all about the cover
		if r.Status != http.StatusOK || len(page.Error) != 0 || page.Album == nil ||
			words(page.Album.Artist) == "" || words(page.Album.Name) == "" {
			return r.temporary()
		}
		if albumScore(artist, album, page.Album.Artist, page.Album.Name) == 0 {
			return Result{State: Miss}
		}
		if page.Album.Images == nil {
			return r.temporary()
		}
		sizes := map[string]int{"small": 1, "medium": 2, "large": 3, "extralarge": 4, "mega": 5}
		best, result, incomplete := -1, Result{State: Miss}, false
		for _, raw := range page.Album.Images {
			var img struct {
				URL  *string `json:"#text"`
				Size string  `json:"size"`
			}
			if json.Unmarshal(raw, &img) != nil || img.URL == nil {
				incomplete = true
				continue
			}
			score, image := sizes[img.Size], *img.URL
			if score > best && catalogImage(image) && !lastFMPlaceholder(image) {
				best, result = score, Result{State: Hit, URL: image}
			}
		}
		if result.State == Miss && incomplete {
			return r.temporary()
		}
		return result
	})
}

func lastFMPlaceholder(image string) bool {
	const placeholder = "2a96cbd8b46e442fc41c2b86b821562f"
	return strings.Contains(strings.ToLower(image), placeholder)
}
