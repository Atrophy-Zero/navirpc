package art

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

func init() {
	registerCatalog("lastfm", func(in CatalogInputs) catalogProvider { return LastFM{APIKey: in.LastFMKey} })
}

type LastFM struct {
	APIKey string
}

func (p LastFM) Resolve(m Meta, fetch Fetch) Result {
	return p.request(m).Resolve(fetch).Result()
}

func (p LastFM) request(m Meta) CatalogRequest {
	if strings.TrimSpace(p.APIKey) == "" {
		return CatalogRequest{unavailable: true}
	}
	artist, album, ok := albumQuery(m)
	if !ok {
		return CatalogRequest{}
	}
	q := url.Values{"method": {"album.getInfo"}, "format": {"json"}, "artist": {artist}, "album": {album}, "api_key": {p.APIKey}}
	return catalogRequest("lastfm", []string{artist, album, q.Get("method"), q.Get("format")}, func(fetch Fetch) Result {
		r, err := fetch(http.MethodGet, "https://ws.audioscrobbler.com/2.0/?"+q.Encode())
		if err != nil {
			return Result{State: Temporary}
		}
		if r.Status != http.StatusOK {
			return r.temporary()
		}
		var page struct {
			Error json.RawMessage `json:"error"`
			Album *struct {
				Artist string `json:"artist"`
				Name   string `json:"name"`
				Images []struct {
					URL  string `json:"#text"`
					Size string `json:"size"`
				} `json:"image"`
			} `json:"album"`
		}
		// last.fm will happily send an API error with HTTP 200, even code 6 tells us fuck all about the cover
		if json.Unmarshal(r.Body, &page) != nil || len(page.Error) != 0 || page.Album == nil ||
			words(page.Album.Artist) == "" || words(page.Album.Name) == "" {
			return r.temporary()
		}
		if albumScore(artist, album, page.Album.Artist, page.Album.Name) == 0 {
			return Result{State: Miss}
		}
		sizes := map[string]int{"small": 1, "medium": 2, "large": 3, "extralarge": 4, "mega": 5}
		best, result := -1, Result{State: Miss}
		for _, img := range page.Album.Images {
			const placeholder = "2a96cbd8b46e442fc41c2b86b821562f"
			if score := sizes[img.Size]; score > best && publicImage(img.URL) && !strings.Contains(strings.ToLower(img.URL), placeholder) {
				best, result = score, Result{State: Hit, URL: img.URL}
			}
		}
		return result
	})
}
