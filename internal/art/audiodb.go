package art

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const AudioDBProvider = "theaudiodb"

var (
	audioDBKey   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	audioDBImage = regexp.MustCompile(`^/images/media/album/thumb/[A-Za-z0-9_-]+\.(?:jpg|jpeg|png)$`)
)

func init() {
	registerCatalog(AudioDBProvider, prepareAudioDB)
}

func AudioDBKey(raw string) (string, bool) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "123", true
	}
	return key, audioDBKey.MatchString(key)
}

func prepareAudioDB(m Meta, in CatalogInputs) CatalogRequest {
	key, ok := AudioDBKey(in.AudioDBKey)
	if !ok {
		return CatalogRequest{unavailable: true}
	}
	artist, album, ok := albumQuery(m)
	if !ok {
		return CatalogRequest{}
	}
	q := url.Values{"s": {artist}, "a": {album}}
	endpoint := "https://www.theaudiodb.com/api/v1/json/" + key + "/searchalbum.php?" + q.Encode()
	req := catalogRequest(AudioDBProvider, []string{artist, album}, func(fetch Fetch) Result {
		reply, err := fetch(http.MethodGet, endpoint)
		if err != nil {
			return Result{State: Temporary}
		}
		switch reply.Status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return Result{State: Temporary, playLocal: true}
		case http.StatusTooManyRequests:
			result := reply.temporary()
			result.WaitMs = max(result.WaitMs, 60_000)
			return result
		case http.StatusOK:
			return audioDBCover(reply, artist, album)
		default:
			return reply.temporary()
		}
	})
	req.paceMs = 2_000
	return req
}

func audioDBCover(reply Reply, artist, album string) Result {
	var page struct {
		Albums  json.RawMessage `json:"album"`
		Message json.RawMessage `json:"Message"`
		Error   json.RawMessage `json:"error"`
	}
	var albums []struct {
		Artist string          `json:"strArtist"`
		Title  string          `json:"strAlbum"`
		Image  json.RawMessage `json:"strAlbumThumb"`
	}
	if json.Unmarshal(reply.Body, &page) != nil || len(page.Message) != 0 || len(page.Error) != 0 ||
		json.Unmarshal(page.Albums, &albums) != nil {
		return reply.temporary()
	}
	best, incomplete := 0, false
	got := Result{State: Miss}
	for _, row := range albums {
		if words(row.Artist) == "" || words(row.Title) == "" {
			incomplete = true
			continue
		}
		score := albumScore(artist, album, row.Artist, row.Title)
		if score == 0 {
			continue
		}
		var image string
		if json.Unmarshal(row.Image, &image) != nil || (strings.TrimSpace(image) != "" && !catalogImage(image)) {
			incomplete = true
			continue
		}
		if score > best && strings.TrimSpace(image) != "" {
			best, got = score, Result{State: Hit, URL: image}
		}
	}
	if got.State == Miss && incomplete {
		return reply.temporary()
	}
	return got
}
