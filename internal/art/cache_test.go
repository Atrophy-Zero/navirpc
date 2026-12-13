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
	front := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	lower := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{})
	other := PrepareCatalog("coverartarchive", Meta{RGID: "00000000-0000-4000-8000-000000000001"}, CatalogInputs{})
	var c CatalogCache
	display := lower.Resolve(func(string, string) (Reply, error) {
		return iTunesCover("Blue", "https://cdn.test/blue.jpg"), nil
	}).Evidence(CatalogEvidence{}, 1_000)
	local := CatalogSlot{Request: lower, Current: display}
	recordCatalog(t, &c, front, 1_000, Reply{Status: 429, Headers: map[string]string{"retry-after": "45"}})
	for _, request := range []CatalogRequest{front, other} {
		if got := c.Plan([]CatalogSlot{sharedSlot(request), local}, 45_999, cacheFallback); got != (CatalogPlan{
			Image: "https://cdn.test/blue.jpg", ImageIndex: 1, ImageUntilMs: 86_401_000, ImageLocal: true, LookupIndex: -1, RecheckMs: 46_000,
		}) {
			t.Fatalf("waiting provider: %+v", got)
		}
	}
	requests := []CatalogSlot{sharedSlot(front), local}
	if got := c.Plan(requests, 46_000, cacheFallback); got.LookupIndex != 0 || got.ImageIndex != 1 {
		t.Fatalf("due front blanked cover: %+v", got)
	}
	recordCatalog(t, &c, front, 46_000, Reply{Status: 307, Headers: map[string]string{"location": "/cover"}})
	if got := c.Plan([]CatalogSlot{sharedSlot(front), sharedSlot(other)}, 46_000, cacheFallback); got.Image != frontURL || got.LookupIndex != -1 {
		t.Fatalf("front did not win: %+v", got)
	}
	recordCatalog(t, &c, other, 46_001, Reply{Status: 503, Headers: map[string]string{"retry-after": "30"}})
	if got := c.Plan(requests, 46_002, cacheFallback); got.Image != frontURL {
		t.Fatalf("host cooldown invalidated an existing hit: %+v", got)
	}
}

func TestCatalogCache_DiscoveryCanUseTaggedFront(t *testing.T) {
	var cache CatalogCache
	m := Meta{Artist: "Band", Album: "Record"}
	search := PrepareCAADiscovery(m, CatalogInputs{CAAFindUntagged: true})
	recordCatalog(t, &cache, search, 1_000, Reply{Status: 200, Body: []byte(
		`{"count":1,"release-groups":[{"id":"` + frontGroup + `","title":"Record","artist-credit":[{"name":"Band"}]}]}`,
	)})
	front := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	saved := recordCatalog(t, &cache, front, 1_100, Reply{Status: 200, Headers: map[string]string{"content-type": "image/jpeg"}})
	cache, err := DecodeCatalogCache(saved)
	if err != nil {
		t.Fatal(err)
	}
	slots := []CatalogSlot{{Discovery: search, Share: true}}
	if got := cache.Plan(slots, 1_999, cacheFallback); got.Image != frontURL || got.LookupIndex != -1 || got.ImageUntilMs != 86_401_000 {
		t.Fatalf("discovered cover: %+v", got)
	}
	other := PrepareCAADiscovery(Meta{Artist: "Band", Album: "Different record"}, CatalogInputs{CAAFindUntagged: true})
	second := []CatalogSlot{{Discovery: other, Share: true}}
	if got := cache.Plan(second, 1_999, cacheFallback); got.LookupIndex != -1 || got.RecheckMs != 2_000 {
		t.Fatalf("second search during pacing: %+v", got)
	}
	if got := cache.Plan(second, 2_000, cacheFallback); got.LookupIndex != 0 {
		t.Fatalf("second search after pacing: %+v", got)
	}
	if got := cache.Plan(slots, 86_401_000, cacheFallback); got.Image != cacheFallback || got.LookupIndex != 0 {
		t.Fatalf("expired discovery: %+v", got)
	}
}

func TestCatalogCache_ReusesDeployedCAAFront(t *testing.T) {
	const deployed = `{"v":1,"entries":[{"key":"coverartarchive:e370e1923c3ef260e2ba85a3ed6482d871b4cf9a314f6eb989dc5d3d6c31e4a1","state":2,"url":"https://coverartarchive.org/release-group/48140466-cff6-3222-bd55-63c27e43190d/front","due":86401000,"expires":86401000}]}`
	cache, err := DecodeCatalogCache([]byte(deployed))
	if err != nil {
		t.Fatal(err)
	}
	front := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	if got := cache.Plan([]CatalogSlot{sharedSlot(front)}, 3_000, cacheFallback); got.Image != frontURL || got.LookupIndex != -1 {
		t.Fatalf("deployed caa cover: %+v", got)
	}
}

func TestCatalogCache_RejectsIdentityInWrongSlot(t *testing.T) {
	for _, e := range []CatalogEvidence{
		{Key: catalogKey(musicBrainzSource, []string{"Band", "Record"}), State: Hit, URL: frontURL, ReleaseGroupID: frontGroup},
		{Key: catalogKey("itunes", []string{"Band", "Record"}), State: Hit, ReleaseGroupID: frontGroup},
	} {
		e.DueMs, e.ExpiresMs = 86_401_000, 86_401_000
		b, err := json.Marshal(catalogSnapshot{Version: catalogCacheVersion, Entries: []CatalogEvidence{e}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeCatalogCache(b); err == nil {
			t.Fatalf("restored invalid identity: %+v", e)
		}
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
	ordered := []CatalogSlot{{Request: PrepareCatalog("itunes", m, CatalogInputs{})}, sharedSlot(PrepareCatalog("coverartarchive", m, CatalogInputs{}))}
	if got := c.Plan(ordered, 2_000, cacheFallback); got.Image != frontURL || got.LookupIndex != -1 {
		t.Fatalf("same request missed: %+v", got)
	}
	for _, raw := range []string{"[]", `["coverartarchive",false]`} {
		names, _ := ParseProviders(raw, true, []string{"coverartarchive"})
		var allowed []CatalogSlot
		for _, name := range names {
			allowed = append(allowed, sharedSlot(PrepareCatalog(name, m, CatalogInputs{})))
		}
		if got := c.Plan(allowed, 2_000, cacheFallback); got.Image != cacheFallback || got.LookupIndex != -1 {
			t.Fatalf("disabled policy reused a cover: %+v", got)
		}
	}
	if got := c.Plan(ordered, 86_401_000, cacheFallback); got.Image != cacheFallback || got.LookupIndex != 1 {
		t.Fatalf("expired hit: %+v", got)
	}
}

func TestCatalogCache_DisabledSharingLeavesCurrentEvidenceUsable(t *testing.T) {
	var c CatalogCache
	front := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	second := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{})
	reference := "https://cdn.test/share/img/opaque-bearer.png"
	hit := func(string, string) (Reply, error) { return iTunesCover("Blue", reference), nil }
	recordCatalog(t, &c, front, 1_000, Reply{Status: 200, Headers: map[string]string{"content-type": "image/png"}})
	o := second.Resolve(hit)
	slots := []CatalogSlot{{Request: front}, {Request: second, Current: o.Evidence(CatalogEvidence{}, 2_000)}}
	if got := c.Plan(slots, 2_001, cacheFallback); got.Image != reference || got.ImageIndex != 1 || got.LookupIndex != 0 || got.RecheckMs != 86_402_000 {
		t.Fatalf("denied shared hit beat current evidence: %+v", got)
	}
	if got := c.Plan(slots[1:], 2_001, cacheFallback); got.Image != reference || got.LookupIndex != -1 {
		t.Fatalf("current evidence repeated the lookup: %+v", got)
	}
	changed := CatalogSlot{Request: PrepareCatalog("itunes", Meta{Artist: "Air", Album: "New"}, CatalogInputs{}), Current: slots[1].Current}
	for _, tt := range []struct {
		now  int64
		slot CatalogSlot
	}{{2_001, changed}, {86_402_000, slots[1]}} {
		if got := c.Plan([]CatalogSlot{tt.slot}, tt.now, cacheFallback); got.Image != cacheFallback || got.LookupIndex != 0 {
			t.Fatalf("stale current evidence: %+v", got)
		}
	}
	frontHit := front.Resolve(func(string, string) (Reply, error) {
		return Reply{Status: 200, Headers: map[string]string{"content-type": "image/png"}}, nil
	})
	if b, err := c.Record(frontHit, 2_000); err != nil || b != nil {
		t.Fatalf("CAA admission overrode sharing policy: %d bytes, %v", len(b), err)
	}
}

func TestCatalogCache_HitPrecedence(t *testing.T) {
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	var c CatalogCache
	hit := Reply{Status: 200, Headers: map[string]string{"content-type": "image/png"}}
	recordCatalog(t, &c, req, 2_000, hit)
	for _, status := range []int{404, 503} {
		o := req.Resolve(func(string, string) (Reply, error) { return Reply{Status: status}, nil })
		slots := []CatalogSlot{{Request: req, Current: o.Evidence(CatalogEvidence{}, 1_000), Share: true}}
		if got := c.Plan(slots, 3_000, cacheFallback); got.Image != frontURL || got.LookupIndex != -1 || got.RecheckMs != 86_402_000 {
			t.Fatalf("local %d hid shared hit: %+v", status, got)
		}
		slots[0].Share = false
		if got := c.Plan(slots, 3_000, cacheFallback); got.Image != cacheFallback || got.LookupIndex != -1 {
			t.Fatalf("sharing off with local %d: %+v", status, got)
		}
	}
	o := req.Resolve(func(string, string) (Reply, error) { return hit, nil })
	slots := []CatalogSlot{{Request: req, Current: o.Evidence(CatalogEvidence{}, 1_000), Share: true}}
	if got := c.Plan(slots, 3_000, cacheFallback); got.Image != frontURL || got.RecheckMs != 86_401_000 {
		t.Fatalf("shared hit replaced a usable local hit: %+v", got)
	}
}

func TestCatalogCache_BothNonhitsHoldTheLaterDeadline(t *testing.T) {
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	reply := Reply{Status: 503}
	o := req.Resolve(func(string, string) (Reply, error) { return reply, nil })
	for _, times := range [][2]int64{{1_000, 2_000}, {2_000, 1_000}} {
		var c CatalogCache
		recordCatalog(t, &c, req, times[0], reply)
		slots := []CatalogSlot{{Request: req, Current: o.Evidence(CatalogEvidence{}, times[1]), Share: true}}
		if got := c.Plan(slots, 16_999, cacheFallback); got.LookupIndex != -1 || got.RecheckMs != 17_000 {
			t.Fatalf("lost retry deadline: %+v", got)
		}
		if got := c.Plan(slots, 17_000, cacheFallback); got.LookupIndex != 0 {
			t.Fatalf("retry remained blocked: %+v", got)
		}
	}
}

func TestCatalogCache_ConfirmedMissAndRetryDeadlines(t *testing.T) {
	var c CatalogCache
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	recordCatalog(t, &c, req, 1_000, Reply{Status: 404})
	requests := []CatalogSlot{sharedSlot(req)}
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
	if _, err := c.Record(o.WithSharing(true), now); err != nil {
		t.Fatal(err)
	}
	if got := c.Plan(requests, now, cacheFallback); got.RecheckMs != math.MaxInt64 || got.LookupIndex != -1 {
		t.Fatalf("unbounded wait wrapped: %+v", got)
	}
}

func TestCatalogCache_UnsharedRetryAndMissStayOnCurrentPlay(t *testing.T) {
	request := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{})
	other := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "New"}, CatalogInputs{})
	var c CatalogCache
	o := request.Resolve(func(string, string) (Reply, error) {
		return Reply{Status: 429, Headers: map[string]string{"retry-after": "45"}}, nil
	})
	b, err := c.Record(o, 1_000)
	if err != nil || !bytes.Contains(b, []byte(`"cooldowns":{"itunes":46000}`)) || bytes.Contains(b, []byte(`"entries"`)) {
		t.Fatalf("cooldown carried album evidence: %s, %v", b, err)
	}
	c, err = DecodeCatalogCache(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Plan([]CatalogSlot{{Request: other}}, 45_999, cacheFallback); got.LookupIndex != -1 || got.RecheckMs != 46_000 {
		t.Fatalf("new album bypassed host wait: %+v", got)
	}
	e := o.Evidence(CatalogEvidence{}, 1_000)
	o = request.Resolve(func(string, string) (Reply, error) { return Reply{Status: 503}, nil })
	slots := []CatalogSlot{{Request: request, Current: o.Evidence(e, 46_000)}, {Request: other}}
	if b, err := c.Record(o, 46_000); err != nil || b != nil {
		t.Fatalf("unshared retry persisted: %d bytes, %v", len(b), err)
	}
	if got := c.Plan(slots, 46_001, cacheFallback); got.LookupIndex != 1 || got.RecheckMs != 76_000 {
		t.Fatalf("current retry was lost or held the other request: %+v", got)
	}
	o = request.Resolve(func(string, string) (Reply, error) { return Reply{Status: 200, Body: []byte(`{"results":[]}`)}, nil })
	slots[0].Current = o.Evidence(slots[0].Current, 76_000)
	if b, err := c.Record(o, 76_000); err != nil || b != nil {
		t.Fatalf("unshared miss persisted: %d bytes, %v", len(b), err)
	}
	if got := c.Plan(slots[:1], 76_001, cacheFallback); got.LookupIndex != -1 || got.RecheckMs != 676_000 {
		t.Fatalf("current miss lost: %+v", got)
	}
}

func TestCatalogCache_OnlyPublicObservationsHaveKeys(t *testing.T) {
	m := Meta{Artist: "synthetic search artist", Album: "synthetic album", TrackID: "native-track"}
	var c CatalogCache
	missing := PrepareCatalog("lastfm", m, CatalogInputs{})
	if got := c.Plan([]CatalogSlot{sharedSlot(missing)}, 1_000, cacheFallback); got.LookupIndex != -1 {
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
	for _, tt := range []struct {
		request CatalogRequest
		reply   Reply
	}{
		{
			PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{}),
			iTunesCover("Blue", "https://cdn.test/share/img/opaque-bearer.png"),
		},
		{
			PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{}),
			iTunesCover("Blue", "https://is1-ssl.mzstatic.com/image/thumb/fake.jpg?signature=fixture"),
		},
		{req, Reply{Status: 200, Body: []byte(`{"album":{"name":"synthetic album","artist":"synthetic search artist","image":[{"#text":"https://cdn.test/cover.jpg"}]}}`)}},
	} {
		o := tt.request.Resolve(func(string, string) (Reply, error) { return tt.reply, nil })
		if o.Result().State != Hit {
			t.Fatal("displayable cover was dropped")
		}
		if b, err := c.Record(o.WithSharing(true), 3_000); err != nil || b != nil {
			t.Fatalf("unqualified cover persisted with sharing on: %d bytes, %v", len(b), err)
		}
	}
}

func TestCatalogCache_PublicCoversRoundTrip(t *testing.T) {
	for _, tt := range []struct {
		provider, image string
		reply           Reply
		unshared        []string
	}{
		{
			"itunes", "https://is1-ssl.mzstatic.com/image/thumb/fixture/100x100bb.jpg",
			iTunesCover("Blue", "https://is1-ssl.mzstatic.com/image/thumb/fixture/100x100bb.jpg"),
			[]string{"https://is1-ssl.mzstatic.com/other/fixture/100x100bb.jpg"},
		},
		{
			"lastfm", "https://lastfm.freetls.fastly.net/i/u/174s/3b54885952161aaea4ce2965b2db1638.png",
			Reply{Status: 200, Body: []byte(`{"album":{"name":"Blue","artist":"Air","image":[{"#text":"https://lastfm.freetls.fastly.net/i/u/174s/3b54885952161aaea4ce2965b2db1638.png"}]}}`)},
			[]string{
				"https://lastfm.freetls.fastly.net/other/174s/3b54885952161aaea4ce2965b2db1638.png",
				"https://lastfm.freetls.fastly.net/i/u/ar0/2a96cbd8b46e442fc41c2b86b821562f.png",
			},
		},
	} {
		t.Run(tt.provider, func(t *testing.T) {
			req := PrepareCatalog(tt.provider, Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{LastFMKey: "fixture"})
			var cache CatalogCache
			raw := recordCatalog(t, &cache, req, 2_000, tt.reply)
			restored, err := DecodeCatalogCache(raw)
			if err != nil {
				t.Fatal(err)
			}
			retry := req.Resolve(func(string, string) (Reply, error) {
				return Reply{Status: 503}, nil
			}).Evidence(CatalogEvidence{}, 1_000)
			slot := CatalogSlot{Request: req, Current: retry, Share: true}
			if got := restored.Plan([]CatalogSlot{slot}, 3_000, cacheFallback); got.Image != tt.image || got.LookupIndex != -1 {
				t.Fatalf("public hit lost to local retry: %+v", got)
			}
			slot.Share = false
			if got := restored.Plan([]CatalogSlot{slot}, 3_000, cacheFallback); got.Image != cacheFallback || got.LookupIndex != -1 {
				t.Fatalf("disabled sharing used a public row: %+v", got)
			}
			for _, image := range append(tt.unshared, tt.image+"?signature=fixture") {
				forged := bytes.ReplaceAll(raw, []byte(tt.image), []byte(image))
				if _, err := DecodeCatalogCache(forged); err == nil {
					t.Fatalf("unqualified stored cover: %s", image)
				}
				o := CatalogObservation{source: tt.provider, key: req.key, result: Result{State: Hit, URL: image}}
				if b, err := cache.Record(o.WithSharing(true), 3_000); err != nil || b != nil {
					t.Fatalf("unqualified cover persisted: %s: %d bytes, %v", image, len(b), err)
				}
			}
		})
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
			if got := c.Plan([]CatalogSlot{sharedSlot(first)}, 1_001, cacheFallback); got.ImageIndex != 0 {
				t.Fatalf("early eviction: %+v", got)
			}
		}
		recordCatalog(t, &c, req, 1_001, Reply{Status: 200, Headers: map[string]string{"content-type": "image/png"}})
	}
	if got := c.Plan([]CatalogSlot{sharedSlot(first), sharedSlot(second)}, 1_001, cacheFallback); got.ImageIndex != 1 || got.LookupIndex != 0 {
		t.Fatalf("entry limit or eviction order: %+v", got)
	}
}

func TestDecodeCatalogCache_CapsSerializedBytes(t *testing.T) {
	var c CatalogCache
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	b := recordCatalog(t, &c, req, 1_000, Reply{Status: 200, Headers: map[string]string{"content-type": "image/jpeg"}})
	b = append(b, bytes.Repeat([]byte(" "), 256<<10-len(b))...)
	if _, err := DecodeCatalogCache(b); err != nil {
		t.Fatalf("snapshot at byte limit: %v", err)
	}
	if _, err := DecodeCatalogCache(append(b, ' ')); err == nil {
		t.Fatal("accepted oversized snapshot")
	}
}

func TestCatalogCache_EvictsOldestWriteAtByteLimit(t *testing.T) {
	var cache CatalogCache
	cover := "https://is1-ssl.mzstatic.com/image/thumb/" + strings.Repeat("a", 140<<10) + "/100x100bb.jpg"
	first := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{})
	second := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Gold"}, CatalogInputs{})
	recordCatalog(t, &cache, first, 1_000, iTunesCover("Blue", cover))
	newCover := strings.Replace(cover, "/100x100bb.jpg", "/200x200bb.jpg", 1)
	snapshot := recordCatalog(t, &cache, second, 2_000, iTunesCover("Gold", newCover))
	restored, err := DecodeCatalogCache(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	slots := []CatalogSlot{sharedSlot(first), sharedSlot(second)}
	if got := restored.Plan(slots, 3_000, cacheFallback); got.LookupIndex != 0 || got.Image != newCover {
		t.Fatal("byte eviction lost the newest cover or retained the oldest")
	}
}

func TestDecodeCatalogCache_RejectsUnqualifiedCover(t *testing.T) {
	var c CatalogCache
	req := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{})
	b := recordCatalog(t, &c, req, 1_000, Reply{Status: 200, Headers: map[string]string{"content-type": "image/jpeg"}})
	for _, raw := range []string{
		"https://coverartarchive.org/release-group/00000000-0000-4000-8000-000000000001/front",
		frontURL + "?signature=opaque",
		"https://cdn.test/share/img/opaque-bearer.png",
	} {
		bad := bytes.Replace(b, []byte(frontURL), []byte(raw), 1)
		if _, err := DecodeCatalogCache(bad); err == nil || err.Error() != "invalid artwork catalog cache" {
			t.Fatalf("unqualified cache hit: %v", err)
		}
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

func sharedSlot(req CatalogRequest) CatalogSlot {
	return CatalogSlot{Request: req, Share: true}
}

func recordCatalog(t *testing.T, c *CatalogCache, req CatalogRequest, now int64, reply Reply) []byte {
	t.Helper()
	o := req.Resolve(func(string, string) (Reply, error) { return reply, nil })
	b, err := c.Record(o.WithSharing(true), now)
	if err != nil || !json.Valid(b) {
		t.Fatalf("catalog observation not saved: %d bytes, %v", len(b), err)
	}
	return b
}
