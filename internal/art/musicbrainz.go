package art

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

const musicBrainzSource = "musicbrainz"

func PrepareCAADiscovery(m Meta, in CatalogInputs) CatalogRequest {
	if !in.CAAFindUntagged || groupID.MatchString(m.RGID) {
		return CatalogRequest{}
	}
	artist, album, ok := albumQuery(m)
	if !ok {
		return CatalogRequest{}
	}
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	query := `releasegroup:"` + escape.Replace(album) + `" AND artist:"` + escape.Replace(artist) + `"`
	const limit = "8"
	q := url.Values{"query": {query}, "fmt": {"json"}, "limit": {limit}}
	req := catalogRequest(musicBrainzSource, []string{query, limit}, func(fetch Fetch) Result {
		reply, err := fetch(http.MethodGet, "https://musicbrainz.org/ws/2/release-group/?"+q.Encode())
		if err != nil {
			return Result{State: Temporary}
		}
		switch reply.Status {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			got := reply.temporary()
			got.WaitMs = max(got.WaitMs, catalogBackoffMs[0])
			return got
		case http.StatusOK:
			return matchReleaseGroup(reply, artist, album)
		default:
			return reply.temporary()
		}
	})
	req.paceMs = 1_000
	return req
}

func matchReleaseGroup(reply Reply, artist, album string) Result {
	var page struct {
		Count  *int `json:"count"`
		Groups *[]struct {
			ID, Title string
			Credit    []struct {
				Name       string
				Joinphrase *string `json:"joinphrase"`
			} `json:"artist-credit"`
		} `json:"release-groups"`
	}
	if json.Unmarshal(reply.Body, &page) != nil || page.Count == nil || page.Groups == nil ||
		*page.Count != len(*page.Groups) || len(*page.Groups) > 8 {
		return reply.temporary()
	}
	best, tied, id := 0, false, ""
	for _, row := range *page.Groups {
		var credit strings.Builder
		for i, part := range row.Credit {
			if words(part.Name) == "" {
				return reply.temporary()
			}
			credit.WriteString(part.Name)
			if i < len(row.Credit)-1 {
				if part.Joinphrase == nil || *part.Joinphrase == "" {
					return reply.temporary()
				}
				credit.WriteString(*part.Joinphrase)
			}
		}
		if !groupID.MatchString(row.ID) || words(row.Title) == "" || words(credit.String()) == "" {
			return reply.temporary()
		}
		score := albumScore(artist, album, credit.String(), row.Title)
		group := strings.ToLower(row.ID)
		switch {
		case score > best:
			best, tied, id = score, false, group
		case score != 0 && score == best && group != id:
			tied = true
		}
	}
	if id == "" || tied {
		return Result{State: Miss}
	}
	return Result{State: Hit, ReleaseGroupID: id}
}
