package art

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Outcome uint8

const (
	Miss Outcome = iota
	Hit
	Temporary
	Unavailable
)

type Result struct {
	State  Outcome
	URL    string
	WaitMs int64
}

type Reply struct {
	Status  int
	Body    []byte
	Headers map[string]string
	At      time.Time
}

// Fetch sends one metadata request without following redirects. Reply headers are lowercase
// and At is the receipt time for HTTP-date retry hints
type Fetch func(method, endpoint string) (Reply, error)

type Provider interface {
	Resolve(Meta, Fetch) Result
}

type CatalogInputs struct {
	LastFMKey string
}

type catalogProvider interface {
	Provider
	request(Meta) CatalogRequest
}

var catalogs = map[string]func(CatalogInputs) catalogProvider{}

func registerCatalog(name string, factory func(CatalogInputs) catalogProvider) {
	catalogs[name] = factory
}

type CatalogRequest struct {
	source      string
	key         string
	lookup      func(Fetch) Result
	unavailable bool
}

type CatalogObservation struct {
	source string
	key    string
	result Result
}

func (o CatalogObservation) Result() Result { return o.result }

func PrepareCatalog(name string, m Meta, inputs CatalogInputs) CatalogRequest {
	if factory := catalogs[name]; factory != nil {
		return factory(inputs).request(m)
	}
	return CatalogRequest{unavailable: true}
}

func catalogRequest(source string, identity []string, lookup func(Fetch) Result) CatalogRequest {
	var key []byte
	for _, part := range identity {
		key = strconv.AppendInt(key, int64(len(part)), 10)
		key = append(key, ':')
		key = append(key, part...)
	}
	hash := sha256.Sum256(key)
	return CatalogRequest{source: source, key: source + ":" + hex.EncodeToString(hash[:]), lookup: lookup}
}

func (r CatalogRequest) Resolve(fetch Fetch) CatalogObservation {
	switch {
	case r.unavailable, r.lookup != nil && fetch == nil:
		return CatalogObservation{result: Result{State: Unavailable}}
	case r.lookup == nil:
		return CatalogObservation{result: Result{State: Miss}}
	default:
		return CatalogObservation{source: r.source, key: r.key, result: r.lookup(fetch)}
	}
}

func (r Reply) temporary() Result {
	return Result{State: Temporary, WaitMs: catalogWait(r.Headers["retry-after"], r.At)}
}

func catalogWait(raw string, now time.Time) int64 {
	raw = strings.TrimSpace(raw)
	if sec, err := strconv.ParseUint(raw, 10, 32); err == nil {
		return int64(sec) * 1000
	}
	if at, err := http.ParseTime(raw); err == nil && !now.IsZero() {
		wait := at.Sub(now)
		if wait > 0 {
			return (wait - 1).Milliseconds() + 1
		}
	}
	return 0
}

func albumQuery(m Meta) (artist, album string, ok bool) {
	artist = m.AlbumArtist
	if strings.TrimSpace(artist) == "" {
		artist = m.Artist
	}
	return artist, m.Album, words(artist) != "" && words(m.Album) != ""
}

func words(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

func editionBase(s string) string {
	for _, suffix := range []string{" deluxe edition", " expanded edition", " anniversary edition", " remastered", " remaster"} {
		if base, ok := strings.CutSuffix(s, suffix); ok && base != "" {
			return base
		}
	}
	return s
}

func albumScore(artist, album, otherArtist, otherAlbum string) int {
	a, b := words(album), words(otherAlbum)
	if a == "" || b == "" || words(artist) == "" || words(artist) != words(otherArtist) {
		return 0
	}
	if a == b {
		return 2
	}
	if editionBase(a) == editionBase(b) {
		return 1
	}
	return 0
}

func parseReference(raw string) (*url.URL, bool) {
	if raw == "" || strings.ContainsFunc(raw, func(r rune) bool {
		return r == '\\' || unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return nil, false
	}
	_, err = url.QueryUnescape(u.RawQuery)
	return u, err == nil
}

func httpsImage(raw string) bool {
	u, ok := parseReference(raw)
	return ok && u.Scheme == "https" && u.Hostname() != ""
}

func publicImage(raw string) bool {
	u, ok := parseReference(raw)
	if !ok || u.Scheme != "https" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") &&
		!strings.HasSuffix(host, ".local") && net.ParseIP(host) == nil
}
