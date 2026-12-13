package art

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"atrophy/navirpc/internal/cardurl"
)

type Outcome uint8

const (
	Unavailable Outcome = iota
	Miss
	Hit
	Temporary
)

type Result struct {
	State          Outcome
	URL            string
	ReleaseGroupID string
	WaitMs         int64
	playLocal      bool
}

type Reply struct {
	Status  int
	Body    []byte
	Headers map[string]string
	At      time.Time
}

type Meta struct {
	RGID        string
	AlbumID     string
	TrackID     string
	Artist      string
	AlbumArtist string
	Album       string
}

// Fetch sends one metadata request without following redirects. Reply headers are lowercase
// and At is the receipt time for HTTP-date retry hints
type Fetch func(method, endpoint string) (Reply, error)

type CatalogInputs struct {
	LastFMKey        string
	ITunesStorefront string
	AudioDBKey       string
	CAAFindUntagged  bool
}

type catalogFactory func(Meta, CatalogInputs) CatalogRequest

var catalogs = map[string]catalogFactory{}

func registerCatalog(name string, factory catalogFactory) {
	catalogs[name] = factory
}

type CatalogRequest struct {
	source      string
	key         string
	lookup      func(Fetch) Result
	paceMs      int64
	unavailable bool
}

func (r CatalogRequest) Paced() bool { return r.key != "" && r.paceMs > 0 }

type CatalogObservation struct {
	source string
	key    string
	result Result
	paceMs int64
	share  bool
}

func (o CatalogObservation) Result() Result { return o.result }

func (o CatalogObservation) WithSharing(allowed bool) CatalogObservation {
	o.share = allowed
	return o
}

func PrepareCatalog(name string, m Meta, inputs CatalogInputs) CatalogRequest {
	if factory := catalogs[name]; factory != nil {
		return factory(m, inputs)
	}
	return CatalogRequest{unavailable: true}
}

func catalogRequest(source string, identity []string, lookup func(Fetch) Result) CatalogRequest {
	return CatalogRequest{source: source, key: catalogKey(source, identity), lookup: lookup}
}

func catalogKey(source string, identity []string) string {
	var key []byte
	for _, part := range identity {
		key = strconv.AppendInt(key, int64(len(part)), 10)
		key = append(key, ':')
		key = append(key, part...)
	}
	hash := sha256.Sum256(key)
	return source + ":" + hex.EncodeToString(hash[:])
}

func (r CatalogRequest) Resolve(fetch Fetch) CatalogObservation {
	switch {
	case r.unavailable, r.lookup != nil && fetch == nil:
		return CatalogObservation{result: Result{State: Unavailable}}
	case r.lookup == nil:
		return CatalogObservation{result: Result{State: Miss}}
	default:
		return CatalogObservation{source: r.source, key: r.key, result: r.lookup(fetch), paceMs: r.paceMs}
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
	for {
		next := s
		for _, suffix := range []string{" deluxe edition", " expanded edition", " anniversary edition", " remastered", " remaster"} {
			if base, ok := strings.CutSuffix(s, suffix); ok && base != "" {
				next = base
				break
			}
		}
		if next == s {
			return s
		}
		s = next
	}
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

func httpsImage(raw string) bool {
	u, ok := cardurl.ParseWeb(raw)
	return ok && u.Scheme == "https"
}

func catalogImage(raw string) bool {
	u, ok := cardurl.ParseWeb(raw)
	return ok && u.Scheme == "https" && catalogHostname(u.Hostname())
}

func catalogHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	dot := strings.LastIndexByte(host, '.')
	if dot <= 0 || net.ParseIP(host) != nil {
		return false
	}
	switch host[dot+1:] {
	case "localhost", "local", "internal":
		return false
	}
	return !strings.HasSuffix(host, ".home.arpa") && strings.ContainsFunc(host[dot+1:], unicode.IsLetter)
}
