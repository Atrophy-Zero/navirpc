package art

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

const cacheFallback = "fallback"

func TestCatalogCache_WaitingFrontDoesNotHideLowerCover(t *testing.T) {
	m := Meta{RGID: frontGroup, Artist: "Air", Album: "Blue"}
	front := PrepareCatalog("coverartarchive", m, CatalogInputs{})
	lower := PrepareCatalog("itunes", m, CatalogInputs{})
	other := PrepareCatalog("coverartarchive", Meta{RGID: "00000000-0000-4000-8000-000000000001"}, CatalogInputs{})
	var c CatalogCache
	recordCatalog(t, &c, lower, 1_000, iTunesCover("Blue", "https://cdn.test/blue.jpg"))
	recordCatalog(t, &c, front, 1_000, Reply{Status: 429, Headers: map[string]string{"retry-after": "45"}})
	for _, request := range []CatalogRequest{front, other} {
		if got := c.Plan([]CatalogRequest{request, lower}, 45_999, cacheFallback); got != (CatalogPlan{
			Image: "https://cdn.test/blue.jpg", ImageIndex: 1, LookupIndex: -1, RecheckMs: 46_000,
		}) {
			t.Fatalf("waiting provider: %+v", got)
		}
	}
	requests := []CatalogRequest{front, lower}
	if got := c.Plan(requests, 46_000, cacheFallback); got.LookupIndex != 0 || got.ImageIndex != 1 {
		t.Fatalf("due front blanked cover: %+v", got)
	}
	recordCatalog(t, &c, front, 46_000, Reply{Status: 307, Headers: map[string]string{"location": "/cover"}})
	if got := c.Plan([]CatalogRequest{front, other}, 46_000, cacheFallback); got.Image != frontURL || got.LookupIndex != -1 {
		t.Fatalf("front did not win: %+v", got)
	}
	recordCatalog(t, &c, other, 46_001, Reply{Status: 503, Headers: map[string]string{"retry-after": "30"}})
	if got := c.Plan(requests, 46_002, cacheFallback); got.Image != frontURL {
		t.Fatalf("host cooldown invalidated an existing hit: %+v", got)
	}
}

func TestCatalogCache_SharesOnlyPermittedIdentity(t *testing.T) {
	var c CatalogCache
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup, TrackID: "one", Artist: "not part of this request"}, CatalogInputs{})
	b := recordCatalog(t, &c, req, 1_000, Reply{Status: 200, Headers: map[string]string{"content-type": "image/jpeg"}})
	c, err := DecodeCatalogCache(b)
	if err != nil {
		t.Fatal(err)
	}
	m := Meta{RGID: strings.ToUpper(frontGroup), TrackID: "two", Artist: "someone else"}
	ordered := []CatalogRequest{PrepareCatalog("itunes", m, CatalogInputs{}), PrepareCatalog("coverartarchive", m, CatalogInputs{})}
	if got := c.Plan(ordered, 2_000, cacheFallback); got.Image != frontURL || got.LookupIndex != -1 {
		t.Fatalf("same request missed: %+v", got)
	}
	for _, raw := range []string{"[]", `["coverartarchive",false]`} {
		names, _ := ParseProviders(raw, true, []string{"coverartarchive"})
		var allowed []CatalogRequest
		for _, name := range names {
			allowed = append(allowed, PrepareCatalog(name, m, CatalogInputs{}))
		}
		if got := c.Plan(allowed, 2_000, cacheFallback); got.Image != cacheFallback || got.LookupIndex != -1 {
			t.Fatalf("disabled policy reused a cover: %+v", got)
		}
	}
	if got := c.Plan(ordered, 86_401_000, cacheFallback); got.Image != cacheFallback || got.LookupIndex != 1 {
		t.Fatalf("expired hit: %+v", got)
	}
}

func TestCatalogCache_ConfirmedMissAndRetryDeadlines(t *testing.T) {
	var c CatalogCache
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	recordCatalog(t, &c, req, 1_000, Reply{Status: 404})
	requests := []CatalogRequest{req}
	if got := c.Plan(requests, 600_999, cacheFallback); got.LookupIndex != -1 || got.RecheckMs != 601_000 {
		t.Fatalf("miss recheck: %+v", got)
	}
	now := int64(601_000)
	for _, delay := range []int64{15_000, 30_000, 60_000, 120_000, 300_000, 300_000} {
		if got := c.Plan(requests, now, cacheFallback); got.LookupIndex != 0 {
			t.Fatalf("due retry: %+v", got)
		}
		recordCatalog(t, &c, req, now, Reply{Status: 503})
		now += delay
		if got := c.Plan(requests, now-1, cacheFallback); got.LookupIndex != -1 || got.RecheckMs != now {
			t.Fatalf("temporary recheck: %+v", got)
		}
	}
	o := req.Resolve(func(string, string) (Reply, error) { return Reply{Status: 503}, nil })
	o.result.WaitMs = math.MaxInt64
	if _, err := c.Record(o, now); err != nil {
		t.Fatal(err)
	}
	if got := c.Plan(requests, now, cacheFallback); got.RecheckMs != math.MaxInt64 || got.LookupIndex != -1 {
		t.Fatalf("unbounded wait wrapped: %+v", got)
	}
}

func TestCatalogCache_OnlyPublicObservationsHaveKeys(t *testing.T) {
	m := Meta{Artist: "synthetic search artist", Album: "synthetic album", TrackID: "native-track"}
	var c CatalogCache
	missing := PrepareCatalog("lastfm", m, CatalogInputs{})
	if got := c.Plan([]CatalogRequest{missing}, 1_000, cacheFallback); got.LookupIndex != -1 {
		t.Fatalf("unavailable provider is due: %+v", got)
	}
	b, err := c.Record(missing.Resolve(nil), 1_000)
	if err != nil || b != nil {
		t.Fatalf("unavailable provider changed the cache: %s, %v", b, err)
	}
	req := PrepareCatalog("lastfm", m, CatalogInputs{LastFMKey: "synthetic-key"})
	b = recordCatalog(t, &c, req, 2_000, Reply{Status: 200, Body: []byte(`{"album":{"name":"synthetic album","artist":"synthetic search artist","image":[]}}`)})
	for _, raw := range []string{"synthetic-key", "synthetic search artist", "synthetic album", m.TrackID, "https://"} {
		if bytes.Contains(b, []byte(raw)) {
			t.Fatal("cache exposed lookup inputs")
		}
	}
	signed := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{}).Resolve(func(string, string) (Reply, error) {
		return iTunesCover("Blue", "https://cdn.test/cover.jpg?sig=synthetic"), nil
	})
	if signed.Result().State != Hit {
		t.Fatal("signed response fixture did not reach the cache boundary")
	}
	if b, err := c.Record(signed, 3_000); err != nil || b != nil {
		t.Fatalf("query-bearing cover persisted: %s, %v", b, err)
	}
}

func TestCatalogCache_EvictsOldestWriteWithoutRefreshingReads(t *testing.T) {
	var c CatalogCache
	var first, second CatalogRequest
	for i := range 129 {
		req := PrepareCatalog("coverartarchive", Meta{RGID: fmt.Sprintf("%08x-cff6-3222-bd55-63c27e43190d", i)}, CatalogInputs{})
		switch i {
		case 0:
			first = req
		case 1:
			second = req
		case 128:
			if got := c.Plan([]CatalogRequest{first}, 1_001, cacheFallback); got.ImageIndex != 0 {
				t.Fatalf("early eviction: %+v", got)
			}
		}
		recordCatalog(t, &c, req, 1_001, Reply{Status: 200, Headers: map[string]string{"content-type": "image/png"}})
	}
	if got := c.Plan([]CatalogRequest{first, second}, 1_001, cacheFallback); got.ImageIndex != 1 || got.LookupIndex != 0 {
		t.Fatalf("entry limit or eviction order: %+v", got)
	}
}

func TestCatalogCache_CapsSerializedBytes(t *testing.T) {
	var c CatalogCache
	first := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "One"}, CatalogInputs{})
	second := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Two"}, CatalogInputs{})
	cover := "https://cdn.test/" + strings.Repeat("&", 25_000)
	recordCatalog(t, &c, first, 1_000, iTunesCover("One", cover))
	b := recordCatalog(t, &c, second, 1_001, iTunesCover("Two", cover))
	c, err := DecodeCatalogCache(b)
	if err != nil || len(b) > 256<<10 {
		t.Fatalf("oversized snapshot: %d bytes, %v", len(b), err)
	}
	if got := c.Plan([]CatalogRequest{first, second}, 1_002, cacheFallback); got.ImageIndex != 1 || got.LookupIndex != 0 {
		t.Fatalf("byte limit failed to evict oldest: image %d, lookup %d", got.ImageIndex, got.LookupIndex)
	}
	oversized := first.Resolve(func(string, string) (Reply, error) {
		return iTunesCover("One", cover+strings.Repeat("&", 25_000)), nil
	})
	if b, err := c.Record(oversized, 1_002); err != nil || b != nil {
		t.Fatalf("oversized entry: %d bytes, %v", len(b), err)
	}
	if got := c.Plan([]CatalogRequest{second}, 1_002, cacheFallback); got.ImageIndex != 0 {
		t.Fatal("oversized entry evicted a usable hit")
	}
}

func TestDecodeCatalogCache_DoesNotTurnBadDataIntoMisses(t *testing.T) {
	var c CatalogCache
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	b := recordCatalog(t, &c, req, 1_000, Reply{Status: 404})
	b = bytes.Replace(b, []byte(`,"state":1`), nil, 1)
	if _, err := DecodeCatalogCache(b); err == nil || err.Error() != "invalid artwork catalog cache" {
		t.Fatalf("broken cached miss: %v", err)
	}
}

func iTunesCover(album, image string) Reply {
	return Reply{Status: 200, Body: fmt.Appendf(nil, `{"results":[{"artistName":"Air","collectionName":%q,"artworkUrl100":%q}]}`, album, image)}
}

func recordCatalog(t *testing.T, c *CatalogCache, req CatalogRequest, now int64, reply Reply) []byte {
	t.Helper()
	b, err := c.Record(req.Resolve(func(string, string) (Reply, error) { return reply, nil }), now)
	if err != nil || !json.Valid(b) {
		t.Fatalf("catalog observation not saved: %d bytes, %v", len(b), err)
	}
	return b
}
