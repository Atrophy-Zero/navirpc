package art

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

func init() {
	registerCatalog("itunes", prepareITunes)
}

func NormalizeITunesStorefront(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	if len(s) != 2 {
		return "", false
	}
	for _, c := range []byte(s) {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return "", false
		}
	}
	return strings.ToUpper(s), true
}

func prepareITunes(m Meta, in CatalogInputs) CatalogRequest {
	country, ok := NormalizeITunesStorefront(in.ITunesStorefront)
	if !ok {
		return CatalogRequest{unavailable: true}
	}
	artist, album, ok := albumQuery(m)
	if !ok {
		return CatalogRequest{}
	}
	q := url.Values{"term": {artist + " " + album}, "entity": {"album"}, "media": {"music"}, "limit": {"5"}}
	identity := []string{artist, album, q.Get("entity"), q.Get("media"), q.Get("limit")}
	if country != "" {
		q.Set("country", country)
		identity = append(identity, country)
	}
	return catalogRequest("itunes", identity, func(fetch Fetch) Result {
		r, err := fetch(http.MethodGet, "https://itunes.apple.com/search?"+q.Encode())
		if err != nil {
			return Result{State: Temporary}
		}
		if r.Status != http.StatusOK {
			return r.temporary()
		}
		var page struct {
			Results *[]json.RawMessage `json:"results"`
		}
		if json.Unmarshal(r.Body, &page) != nil || page.Results == nil {
			return r.temporary()
		}
		best, incomplete := 0, false
		result := Result{State: Miss}
		for _, raw := range *page.Results {
			var row struct {
				Artist string `json:"artistName"`
				Album  string `json:"collectionName"`
				URL    string `json:"artworkUrl100"`
			}
			if json.Unmarshal(raw, &row) != nil || words(row.Artist) == "" || words(row.Album) == "" || strings.TrimSpace(row.URL) == "" {
				incomplete = true
				continue
			}
			score := albumScore(artist, album, row.Artist, row.Album)
			if score > best && catalogImage(row.URL) {
				best, result = score, Result{State: Hit, URL: row.URL}
			}
		}
		if result.State == Miss && incomplete {
			return r.temporary()
		}
		return result
	})
}
