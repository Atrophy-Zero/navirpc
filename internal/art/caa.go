package art

import (
	"mime"
	"net/http"
	"regexp"
	"strings"

	"atrophy/navirpc/internal/cardurl"
)

func init() {
	register("coverartarchive", func(map[string]string) (legacyProvider, error) { return legacyCAA{}, nil })
	registerCatalog("coverartarchive", func(CatalogInputs) catalogProvider { return CAA{} })
}

// the default provider when art is on, Cover Art Archive by release-group mbid.
type legacyCAA struct{}

func (legacyCAA) Resolve(m Meta, _ Getter) (string, bool) {
	if m.RGID == "" {
		return "", false
	}
	return "https://coverartarchive.org/release-group/" + m.RGID + "/front", true
}

type CAA struct{}

var groupID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (p CAA) Resolve(m Meta, fetch Fetch) Result {
	return p.request(m).Resolve(fetch).Result()
}

func (CAA) request(m Meta) CatalogRequest {
	if !groupID.MatchString(m.RGID) {
		return CatalogRequest{}
	}
	id := strings.ToLower(m.RGID)
	endpoint := "https://coverartarchive.org/release-group/" + id + "/front"
	return catalogRequest("coverartarchive", []string{id}, func(fetch Fetch) Result {
		r, err := fetch(http.MethodHead, endpoint)
		if err != nil {
			return Result{State: Temporary}
		}
		switch r.Status {
		case http.StatusTemporaryRedirect:
			where := r.Headers["location"]
			if u, ok := cardurl.ParseReference(where); ok &&
				(u.Scheme == "" || u.Scheme == "http" || u.Scheme == "https") &&
				(u.Hostname() != "" || !u.IsAbs() && !strings.HasPrefix(where, "//") && u.Path != "") {
				// the redirect is evidence for the front route, leave the actual fetch to Discord
				return Result{State: Hit, URL: endpoint}
			}
		case http.StatusOK:
			media, _, err := mime.ParseMediaType(r.Headers["content-type"])
			if err == nil && strings.HasPrefix(media, "image/") && media != "image/" {
				return Result{State: Hit, URL: endpoint}
			}
		case http.StatusNotFound, http.StatusGone:
			return Result{State: Miss}
		}
		return r.temporary()
	})
}
