package art

import (
	"mime"
	"net/http"
	"regexp"
	"strings"

	"atrophy/navirpc/internal/cardurl"
)

const (
	caaSource = "coverartarchive"
	caaFront  = "https://coverartarchive.org/release-group/"
)

func init() {
	register(caaSource, func(map[string]string) (legacyProvider, error) { return legacyCAA{}, nil })
	registerCatalog(caaSource, prepareCAA)
}

// the default provider when art is on, Cover Art Archive by release-group mbid.
type legacyCAA struct{}

func (legacyCAA) Resolve(m Meta, _ Getter) (string, bool) {
	if m.RGID == "" {
		return "", false
	}
	return caaFront + m.RGID + "/front", true
}

var groupID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func prepareCAA(m Meta, _ CatalogInputs) CatalogRequest {
	if !groupID.MatchString(m.RGID) {
		return CatalogRequest{}
	}
	id := strings.ToLower(m.RGID)
	endpoint := caaFront + id + "/front"
	return catalogRequest(caaSource, []string{id}, func(fetch Fetch) Result {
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

func sharedCAAFront(key, raw string) bool {
	path, ok := strings.CutPrefix(raw, caaFront)
	if !ok {
		return false
	}
	id, ok := strings.CutSuffix(path, "/front")
	return ok && groupID.MatchString(id) && id == strings.ToLower(id) && key == catalogKey(caaSource, []string{id})
}
