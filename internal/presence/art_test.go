package presence

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"atrophy/navirpc/internal/art"
	"atrophy/navirpc/internal/auth"
)

const (
	caaRoute  = "coverartarchive"
	testGroup = "48140466-cff6-3222-bd55-63c27e43190d"
	testFront = "https://coverartarchive.org/release-group/" + testGroup + "/front"
	testLogo  = "https://images.test/navidrome.png"
	testCover = "https://images.test/100x100bb.jpg"
)

func frontReply(_, _ string) (art.Reply, error) {
	return art.Reply{Status: 307, Headers: map[string]string{"location": "https://images.test/front.jpg"}}, nil
}

func searchReply() art.Reply {
	return searchCover(testCover)
}

func searchCover(image string) art.Reply {
	return art.Reply{Status: 200, Body: []byte(`{"results":[{"artistName":"Album Artist","collectionName":"Album","artworkUrl100":"` + image + `"}]}`)}
}

func releaseReport(state, title string) Report {
	r := cutoverReport(state, "phone", title)
	r.Track.RGID, r.Track.AlbumArtist = testGroup, "Album Artist"
	return r
}

func (h *cutoverRig) release(user, state, title string) {
	h.t.Helper()
	h.must(h.PlaybackReport(user, h.now.Unix(), releaseReport(state, title)))
}

func (h *cutoverRig) tick() {
	h.t.Helper()
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.drain()
}

func (h *cutoverRig) nextOn(queue, user string) {
	h.t.Helper()
	i := slices.IndexFunc(h.pending, func(task cutoverTask) bool {
		return task.queue == queue && task.payload == user
	})
	if i < 0 {
		h.t.Fatalf("no %s task for %s: %v", queue, user, h.pending)
	}
	t := h.pending[i]
	copy(h.pending[1:i+1], h.pending[:i])
	h.pending[0] = t
}

func (h *cutoverRig) artwork(handle, title, image string) Activity {
	h.t.Helper()
	c, ok := h.remote.visible[handle]
	if !ok || c.card.Details != title || c.card.LargeImage != image {
		h.t.Fatalf("card %s: present=%v title=%q image=%q", handle, ok, c.card.Details, c.card.LargeImage)
	}
	return c.card
}

func TestCutover_ArtAdoptionAndMissedWake(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute}, SharePublic: true}, Fallback: testLogo}
	calls := 0
	h.ArtFetch = func(method, url string) (art.Reply, error) {
		calls++
		if method != "HEAD" || url != testFront {
			t.Fatal("not a CAA front request")
		}
		return frontReply(method, url)
	}
	h.must(h.Start())
	old := []byte(`{"Key":{"Epoch":"` + h.scheduled + `","TrackID":"one","Policy":"coverartarchive"},"Image":"https://images.test/old","UntilMs":160000}`)
	h.must(h.store.Set("v2:art:u", old))
	h.advance(1)
	h.release("u", "playing", "one")
	h.nextOn(artQueue, "u")
	h.must(h.step())
	if calls != 0 || h.store.rows[OwnerPrefix+"u"] != nil {
		t.Fatal("art adopted a binding")
	}
	h.nextOn(publishLane("u"), "u")
	h.must(h.step())
	first := h.artwork("card-1", "one", testLogo)
	intent := bytes.Clone(h.store.rows[IntentPrefix+"u"])

	h.must(h.step()) // startup scan can finally queue art now that the publisher has a binding
	h.nextOn(artQueue, "u")
	h.refuse = "u"
	if err := h.step(); err == nil || calls != 1 || h.store.rows[catalogKey] == nil {
		t.Fatalf("missed artwork wake: calls=%d err=%v", calls, err)
	}
	for _, task := range h.pending {
		h.status[task.id] = "failed"
	}
	h.pending = nil
	h.refuse = ""
	h.tick()
	card := h.artwork("card-1", "one", testFront)
	owner := h.ownerRecord().Active
	if calls != 1 || h.renewals != 1 || owner.Revision != 1 || owner.LastCard.LargeImage != testFront ||
		h.store.rows[artPrefix+"u"] != nil || !bytes.Equal(intent, h.store.rows[IntentPrefix+"u"]) ||
		!bytes.Equal(old, h.store.rows["v2:art:u"]) || card.Start != first.Start || card.End != first.End {
		t.Fatal("art recovery changed playback, clock or binding")
	}
}

func TestCutover_ListenersShareOneLookup(t *testing.T) {
	h := newCutover(t)
	h.ReadBindings = func() (auth.Bindings, error) {
		return auth.ParseBindings(`[{"username":"u","token":"seed"},{"username":"v","token":"other"}]`, "app"), nil
	}
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute}, SharePublic: true}, Fallback: testLogo}
	calls := 0
	h.ArtFetch = func(method, url string) (art.Reply, error) {
		calls++
		return frontReply(method, url)
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.release("v", "playing", "two")
	h.must(h.step())
	h.artwork("card-1", "one", testLogo)
	if calls != 0 {
		t.Fatal("publisher looked up artwork")
	}
	h.must(h.step())
	h.must(h.step())
	h.artwork("card-2", "two", testFront)
	h.drain()
	h.artwork("card-1", "one", testFront)
	if calls != 1 || h.renewals != 2 || len(h.remote.history) != 3 ||
		h.ownerRecord().Active.LastCard.LargeImage != testFront || !bytes.Contains(h.store.rows[catalogKey], []byte(testFront)) {
		t.Fatalf("shared artwork: lookups=%d requests=%d", calls, len(h.remote.history))
	}
}

func TestCutover_SameAlbumSkipPicksUpSharedCover(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute}, SharePublic: true}, Fallback: testLogo}
	calls := 0
	h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
		calls++
		if calls != 1 {
			t.Fatal("duplicate lookup")
		}
		h.advance(1)
		h.release("u", "playing", "two")
		h.nextOn(publishLane("u"), "u")
		h.must(h.step())
		h.artwork("card-1", "two", testLogo)
		return frontReply(method, endpoint)
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.nextOn(publishLane("u"), "u")
	h.must(h.step())
	h.drain()
	h.artwork("card-1", "two", testFront)
}

const sharedITunesCover = "https://is1-ssl.mzstatic.com/image/thumb/fixture/100x100bb.jpg"

func TestCutover_PreferredMissAdoptsCachedCover(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute, "itunes"}, SharePublic: true}, Fallback: testLogo}
	var requests []string
	h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
		requests = append(requests, method)
		switch {
		case slices.Equal(requests, []string{"GET"}) && strings.HasPrefix(endpoint, "https://itunes.apple.com/"):
			h.advance(1)
			h.release("u", "playing", "two")
			h.nextOn(publishLane("u"), "u")
			h.must(h.step())
			h.artwork("card-1", "two", testLogo)
			return searchCover(sharedITunesCover), nil
		case slices.Equal(requests, []string{"GET", "HEAD"}) && endpoint == testFront:
			return art.Reply{Status: 404}, nil
		default:
			return art.Reply{}, errors.New("unexpected artwork request")
		}
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	first := releaseReport("playing", "one")
	first.Track.RGID = ""
	h.must(h.PlaybackReport("u", h.now.Unix(), first))
	h.drain()
	h.artwork("card-1", "two", sharedITunesCover)
	if !slices.Equal(requests, []string{"GET", "HEAD"}) || len(h.remote.history) != 3 {
		t.Fatalf("cover adoption: lookups=%v sends=%d", requests, len(h.remote.history))
	}
}

func TestCutover_PacedHitCatchesSameAlbumSuccessor(t *testing.T) {
	const cover = "https://r2.theaudiodb.com/images/media/album/thumb/cover-1.jpg"
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{art.AudioDBProvider}, SharePublic: true}, Fallback: testLogo}
	requests := 0
	h.ArtFetch = func(method, _ string) (art.Reply, error) {
		requests++
		if requests != 1 || method != "GET" {
			t.Fatal("duplicate artwork request")
		}
		h.advance(1)
		h.release("u", "playing", "two")
		h.nextOn(publishLane("u"), "u")
		h.must(h.step())
		h.artwork("card-1", "two", testLogo)
		if len(h.pending) != 0 {
			t.Fatalf("queued a redundant artwork task inside pacing: %v", h.pending)
		}
		return art.Reply{Status: 200, Body: []byte(`{"album":[{"strArtist":"Album Artist","strAlbum":"Album","strAlbumThumb":"` + cover + `"}]}`)}, nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "two", cover)
	if requests != 1 || len(h.remote.history) != 3 || h.remote.history[2].op != update {
		t.Fatalf("paced cover adoption: lookups=%d sends=%d", requests, len(h.remote.history))
	}
}

func TestCutover_PacedHitSurvivesPendingFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const cover = "https://r2.theaudiodb.com/images/media/album/thumb/cover-1.jpg"
		h := newCutover(t)
		h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{art.AudioDBProvider}, SharePublic: true}, Fallback: testLogo}
		started, finish := make(chan struct{}), make(chan struct{})
		dispatched, acknowledge := make(chan struct{}), make(chan struct{})
		calls := 0
		h.ArtFetch = func(string, string) (art.Reply, error) {
			calls++
			album := "Album"
			if calls == 2 {
				album = "Other Album"
				close(started)
				<-finish
			}
			return art.Reply{Status: 200, Body: []byte(`{"album":[{"strArtist":"Album Artist","strAlbum":"` + album + `","strAlbumThumb":"` + cover + `"}]}`)}, nil
		}
		h.must(h.Start())
		h.drain()
		h.advance(1)
		h.release("u", "playing", "one")
		h.drain()
		h.artwork("card-1", "one", cover)
		h.advance(21)
		report := func(title string) {
			r := releaseReport("playing", title)
			r.Track.Album = "Other Album"
			h.must(h.PlaybackReport("u", h.now.Unix(), r))
		}
		report("two")
		h.nextOn(artQueue, "u")
		artDone, pubDone := make(chan error, 1), make(chan error, 1)
		go func() { artDone <- h.step() }()
		<-started
		h.advance(1)
		report("three")
		if len(h.pending) != 1 || h.pending[0].queue != publishLane("u") {
			t.Errorf("pacing should leave only the publisher queued: %v", h.pending)
		}
		h.advance(2)
		h.remote.outcome = func(c cardCall) (bool, error) {
			if c.card.LargeImage == testLogo {
				close(dispatched)
				<-acknowledge
			}
			return true, nil
		}
		go func() { pubDone <- h.step() }()
		<-dispatched
		s := h.ownerRecord().Active
		if s.Pending != update || s.LastCard == nil || s.LastCard.LargeImage != cover {
			t.Error("fallback update didn't overlap the acknowledged cover")
		}
		close(finish)
		h.must(<-artDone)
		close(acknowledge)
		h.must(<-pubDone)
		h.drain()
		h.artwork("card-1", "three", cover)
		if calls != 2 || len(h.remote.history) != 4 || h.remote.history[3].op != update {
			t.Fatalf("paced handoff: lookups=%d sends=%d", calls, len(h.remote.history))
		}
	})
}

func TestCutover_CoverLandsBeforeReportPlansArt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		creating  bool
		wantSends int
	}{
		{"existing card", false, 3},
		{"first create in flight", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newCutover(t)
				h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{"itunes"}, SharePublic: true}, Fallback: testLogo}
				h.must(h.Start())
				h.drain()
				h.advance(1)
				if tc.creating {
					r := h.ownerRecord()
					r.RateUntilMs = h.now.UnixMilli() + 1_000
					h.must((runtimeStore{h.KV}).SaveOwner("u", r))
				}
				lookupStarted, finishLookup := make(chan struct{}), make(chan struct{})
				createStarted, finishCreate := make(chan struct{}), make(chan struct{})
				defer close(finishCreate)
				lookups := 0
				h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
					lookups++
					if lookups != 1 || method != "GET" || !strings.HasPrefix(endpoint, "https://itunes.apple.com/") {
						return art.Reply{}, errors.New("unexpected artwork request")
					}
					close(lookupStarted)
					<-finishLookup
					return searchCover(sharedITunesCover), nil
				}
				h.release("u", "playing", "one")
				h.nextOn(publishLane("u"), "u")
				h.must(h.step())
				h.nextOn(artQueue, "u")
				lookupDone, createDone := make(chan error, 1), make(chan error, 1)
				go func() { lookupDone <- h.step() }()
				<-lookupStarted
				h.advance(1)
				if tc.creating {
					h.remote.outcome = func(c cardCall) (bool, error) {
						if c.op == create {
							close(createStarted)
							<-finishCreate
						}
						return true, nil
					}
				}
				h.Enqueue = func(queue string, payload []byte) (string, error) {
					id, err := h.enqueue(queue, payload)
					if queue != publishLane("u") || err != nil {
						return id, err
					}
					h.Enqueue = h.enqueue
					h.nextOn(queue, "u")
					if tc.creating {
						go func() { createDone <- h.step() }()
						<-createStarted
					} else {
						err = h.step()
					}
					close(finishLookup)
					return id, errors.Join(err, <-lookupDone)
				}
				h.release("u", "playing", "two")
				if tc.creating && h.ownerRecord().Active.LastCard != nil {
					t.Error("create was acknowledged before report artwork planning")
				}
				last := h.remote.history[len(h.remote.history)-1]
				if last.card.Details != "two" || last.card.LargeImage != testLogo || h.store.rows["v2:w:a:u"] != nil {
					t.Errorf("fallback dispatch or stale wake: %+v", last.card)
				}
				if len(h.pending) != 1 || h.pending[0].queue != artQueue {
					t.Errorf("cached cover did not queue artwork: %v", h.pending)
				}
				if tc.creating {
					finishCreate <- struct{}{}
					h.must(<-createDone)
				}
				h.drain()
				h.artwork("card-1", "two", sharedITunesCover)
				if lookups != 1 || len(h.remote.history) != tc.wantSends || h.remote.history[len(h.remote.history)-1].op != update {
					t.Fatalf("cached cover adoption: lookups=%d sends=%d", lookups, len(h.remote.history))
				}
			})
		})
	}
}

func TestCutover_ListenersShareITunesByStorefront(t *testing.T) {
	const (
		usImage = "https://is1-ssl.mzstatic.com/image/thumb/us/100x100bb.jpg"
		gbImage = "https://is1-ssl.mzstatic.com/image/thumb/gb/100x100bb.jpg"
	)
	h := newCutover(t)
	h.ReadBindings = func() (auth.Bindings, error) {
		return auth.ParseBindings(`[{"username":"u","token":"seed"},{"username":"v","token":"other"}]`, "app"), nil
	}
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{"itunes", caaRoute}, SharePublic: true}, Fallback: testLogo}
	var requests []string
	h.ArtFetch = func(method, url string) (art.Reply, error) {
		if method != "GET" || !strings.HasPrefix(url, "https://itunes.apple.com/search?") {
			t.Fatal("a lower cover triggered a request")
		}
		if strings.Contains(url, "country=GB&") {
			requests = append(requests, "GB")
			return searchCover(gbImage), nil
		}
		requests = append(requests, "default")
		return searchCover(usImage), nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	var cache art.CatalogCache
	request := art.PrepareCatalog(caaRoute, art.Meta{RGID: testGroup}, art.CatalogInputs{})
	saved, err := cache.Record(request.Resolve(frontReply).WithSharing(true), h.now.UnixMilli())
	h.must(err)
	h.must(h.store.Set(catalogKey, saved))
	h.release("u", "playing", "one")
	h.release("v", "playing", "two")
	h.drain()
	h.artwork("card-1", "one", usImage)
	h.artwork("card-2", "two", usImage)
	h.art.Catalog.ITunesStorefront = "GB"
	h.tick()
	h.artwork("card-1", "one", gbImage)
	h.artwork("card-2", "two", gbImage)
	if !slices.Equal(requests, []string{"default", "GB"}) {
		t.Fatalf("storefront requests: %v", requests)
	}
}

func TestCutover_ArtFallsBackWithoutReadablePermittedCache(t *testing.T) {
	var shared art.CatalogCache
	req := art.PrepareCatalog(caaRoute, art.Meta{RGID: testGroup}, art.CatalogInputs{})
	hit, err := shared.Record(req.Resolve(frontReply).WithSharing(true), 100_000)
	if err != nil || len(hit) == 0 {
		t.Fatalf("preloaded catalog: %v", err)
	}
	for _, tc := range []struct {
		name, raw string
		readFails bool
		cache     []byte
	}{
		{"disabled", "[]", false, hit},
		{"malformed policy", `["coverartarchive",42]`, false, hit},
		{"unreadable", `["coverartarchive"]`, true, hit},
		{"corrupt cache", `["coverartarchive"]`, false, []byte(`{"v":2}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCutover(t)
			h.ReadBindings = func() (auth.Bindings, error) {
				return auth.ParseBindings(`[{"username":"u","token":"seed","config":"{\"small_image\":\"https://images.test/icon.png\"}"}]`, "app"), nil
			}
			names, _ := art.ParseProviders(tc.raw, true, nil)
			h.art = ArtSettings{Policy: ArtPolicy{Providers: names, SharePublic: true}, Fallback: testLogo}
			h.ArtFetch = func(string, string) (art.Reply, error) {
				t.Fatal("lookup without a readable and permitted cache")
				return art.Reply{}, nil
			}
			h.must(h.Start())
			h.drain()
			h.must(h.store.Set(catalogKey, tc.cache))
			if tc.readFails {
				h.store.failGet = catalogKey
			}
			h.advance(1)
			wantErr := tc.readFails || tc.name == "corrupt cache"
			if err := h.PlaybackReport("u", h.now.Unix(), releaseReport("playing", "one")); (err != nil) != wantErr {
				t.Fatalf("report cache error: %v", err)
			}
			if err := h.step(); (err != nil) != wantErr {
				t.Fatalf("owner cache error: %v", err)
			}
			card := h.artwork("card-1", "one", testLogo)
			if card.SmallImage != "https://images.test/icon.png" || h.ownerRecord().Active.LastCard.LargeImage != testLogo ||
				len(h.pending) != 0 || !bytes.Equal(tc.cache, h.store.rows[catalogKey]) {
				t.Fatal("lost independent assets or touched the cached observation")
			}
		})
	}
}

func TestCutover_ArtPolicyChangesAtReservation(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute}, SharePublic: true}, Fallback: testLogo}
	h.ArtFetch = frontReply
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "one", testFront)
	h.Artwork = func() ArtSettings {
		if bytes.Contains(h.store.rows[OwnerPrefix+"u"], []byte(`"Pending":"update"`)) {
			h.art.Policy.Providers = nil
		}
		return h.art
	}
	h.advance(1)
	h.release("u", "playing", "two")
	h.drain()
	h.artwork("card-1", "two", testLogo)
	o := h.ownerRecord().Active
	if len(h.remote.history) != 3 || o.Pending != "" || o.Revision != 1 || o.LastCard.LargeImage != testLogo || h.renewals != 1 {
		t.Fatal("policy edit at reservation leaked the old cover or changed the binding")
	}
}

func TestCutover_ProgressKeepsLookupForSameRequest(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{"itunes"}}, Fallback: testLogo}
	requests := 0
	h.ArtFetch = func(string, string) (art.Reply, error) {
		requests++
		if requests == 1 {
			r := releaseReport("playing", "one")
			r.Track.Artist = "New track artist"
			h.must(h.PlaybackReport("u", h.now.Unix(), r))
		}
		return searchReply(), nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "starting", "one")
	h.must(h.step())
	h.artwork("card-1", "one", testLogo)
	h.drain()
	h.tick()
	h.artwork("card-1", "one", testCover)
	if i := h.intentRecord(); requests != 1 || len(h.remote.history) != 2 || i.Seq != 2 || i.PlaySeq != 1 {
		t.Fatalf("continued play: lookups=%d publishes=%d seq=%d play=%d", requests, len(h.remote.history), i.Seq, i.PlaySeq)
	}
}

func TestCutover_ChangedRequestDropsLateCover(t *testing.T) {
	for _, change := range []string{"album artist", "storefront"} {
		t.Run(change, func(t *testing.T) {
			h := newCutover(t)
			h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{"itunes"}, SharePublic: true}, Fallback: testLogo}
			h.ArtFetch = func(string, string) (art.Reply, error) {
				r := releaseReport("playing", "one")
				if change == "storefront" {
					h.art.Catalog.ITunesStorefront = "GB"
				} else {
					r.Track.AlbumArtist = "Other album artist"
				}
				h.must(h.PlaybackReport("u", h.now.Unix(), r))
				return searchCover("https://is1-ssl.mzstatic.com/image/thumb/stale/100x100bb.jpg"), nil
			}
			h.must(h.Start())
			h.drain()
			h.advance(1)
			h.release("u", "starting", "one")
			h.must(h.step())
			h.must(h.step())
			if i := h.intentRecord(); i.Seq != 2 || i.PlaySeq != 1 || h.store.rows[artPrefix+"u"] != nil || h.store.rows["v2:w:a:u"] != nil {
				t.Fatal("late result crossed a request change")
			}
			if change == "storefront" && h.store.rows[catalogKey] != nil {
				t.Fatal("old storefront wrote a shared cover")
			}
			h.artwork("card-1", "one", testLogo)
		})
	}
}

func TestCutover_LastFMKeyReplacementDoesNotInheritBackoff(t *testing.T) {
	const cover = "https://lastfm.freetls.fastly.net/i/u/300x300/3b54885952161aaea4ce2965b2db1638.png"
	h := newCutover(t)
	h.art = ArtSettings{
		Policy: ArtPolicy{Providers: []string{"lastfm"}, SharePublic: true}, Fallback: testLogo,
		Catalog: art.CatalogInputs{LastFMKey: "fixture-rejected"},
	}
	var requests int
	h.ArtFetch = func(_, endpoint string) (art.Reply, error) {
		requests++
		if strings.Contains(endpoint, "api_key=fixture-rejected&") {
			return art.Reply{Status: 200, Body: []byte(`{"error":10}`)}, nil
		}
		if !strings.Contains(endpoint, "api_key=fixture-replacement&") {
			t.Fatal("unexpected fixture key")
		}
		return art.Reply{Status: 200, Body: []byte(`{"album":{"artist":"Album Artist","name":"Album","image":[{"#text":"` + cover + `"}]}}`)}, nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "one", testLogo)
	memo, err := (runtimeStore{h.KV}).art("u")
	if err != nil || memo.Evidence["lastfm"].State != art.Temporary || h.store.rows[catalogKey] != nil {
		t.Fatalf("credential retry: memo=%+v shared=%v err=%v", memo.Evidence["lastfm"], h.store.rows[catalogKey] != nil, err)
	}
	h.art.Catalog.LastFMKey = "fixture-replacement"
	h.tick()
	h.artwork("card-1", "one", cover)
	if requests != 2 || !bytes.Contains(h.store.rows[catalogKey], []byte(cover)) {
		t.Fatalf("corrected key: requests=%d shared=%v", requests, h.store.rows[catalogKey] != nil)
	}
}

func TestCutover_AudioDBKeyReplacementAndSharedCover(t *testing.T) {
	const cover = "https://r2.theaudiodb.com/images/media/album/thumb/cover-1.jpg"
	h := newCutover(t)
	h.ReadBindings = func() (auth.Bindings, error) {
		return auth.ParseBindings(`[{"username":"u","token":"seed"},{"username":"v","token":"other"}]`, "app"), nil
	}
	h.art = ArtSettings{
		Policy: ArtPolicy{Providers: []string{art.AudioDBProvider}, SharePublic: true}, Fallback: testLogo,
		Catalog: art.CatalogInputs{AudioDBKey: "fixture-rejected"},
	}
	var calls []string
	h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
		calls = append(calls, method+" "+endpoint)
		if strings.Contains(endpoint, "/fixture-rejected/") {
			return art.Reply{Status: 404}, nil
		}
		return art.Reply{Status: 200, Body: []byte(`{"album":[{"strArtist":"Album Artist","strAlbum":"Album","strAlbumThumb":"` + cover + `"}]}`)}, nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "one", testLogo)
	h.art.Catalog.AudioDBKey = "fixture-replacement"
	h.advance(2)
	h.tick()
	h.artwork("card-1", "one", cover)
	h.art.Catalog.AudioDBKey = ""
	h.release("v", "playing", "two")
	h.drain()
	h.artwork("card-3", "two", cover)
	if !slices.Equal(calls, []string{
		"GET https://www.theaudiodb.com/api/v1/json/fixture-rejected/searchalbum.php?a=Album&s=Album+Artist",
		"GET https://www.theaudiodb.com/api/v1/json/fixture-replacement/searchalbum.php?a=Album&s=Album+Artist",
	}) || bytes.Contains(h.store.rows[catalogKey], []byte("fixture-")) {
		t.Fatalf("album lookups: %d", len(calls))
	}
}

func TestCutover_DiscoverySurvivesPlayMemoRoundTrip(t *testing.T) {
	h := newCutover(t)
	h.art = discoverySettings(false, caaRoute)
	var calls []string
	h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
		calls = append(calls, method)
		if method == "GET" && strings.HasPrefix(endpoint, "https://musicbrainz.org/ws/2/release-group/?") {
			return discoveryReply(), nil
		}
		if method == "HEAD" && endpoint == testFront {
			return frontReply(method, endpoint)
		}
		t.Fatal("unexpected cover request")
		return art.Reply{}, nil
	}
	startDiscovery(h)
	intent := bytes.Clone(h.store.rows[IntentPrefix+"u"])
	h.must(h.step())
	memo, err := (runtimeStore{h.KV}).art("u")
	if err != nil || memo.Discovery.ReleaseGroupID != testGroup || memo.Discovery.URL != "" || len(memo.Evidence) != 0 ||
		!slices.Equal(calls, []string{"GET"}) {
		t.Fatalf("first art turn: calls=%v memo=%+v err=%v", calls, memo, err)
	}
	h.artwork("card-1", "one", testLogo)
	h.drain()
	h.artwork("card-1", "one", testFront)
	memo, err = (runtimeStore{h.KV}).art("u")
	var snapshot struct{ Entries []art.CatalogEvidence }
	if err != nil || memo.Evidence[caaRoute].URL != testFront || memo.Discovery.ReleaseGroupID != testGroup ||
		!slices.Equal(calls, []string{"GET", "HEAD"}) || !bytes.Equal(intent, h.store.rows[IntentPrefix+"u"]) || h.renewals != 1 ||
		json.Unmarshal(h.store.rows[catalogKey], &snapshot) != nil || len(snapshot.Entries) != 0 {
		t.Fatalf("local cover: calls=%v memo=%+v shared=%v err=%v", calls, memo, snapshot.Entries, err)
	}
}

func TestCutover_DiscoveredGroupWithoutFrontFallsThrough(t *testing.T) {
	h := newCutover(t)
	h.art = discoverySettings(true, caaRoute, "itunes")
	var calls []string
	h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
		switch {
		case method == "GET" && strings.HasPrefix(endpoint, "https://musicbrainz.org/"):
			calls = append(calls, "musicbrainz")
			return discoveryReply(), nil
		case method == "HEAD" && endpoint == testFront:
			calls = append(calls, "caa")
			return art.Reply{Status: 404}, nil
		case method == "GET" && strings.HasPrefix(endpoint, "https://itunes.apple.com/"):
			calls = append(calls, "itunes")
			return searchReply(), nil
		default:
			t.Fatal("unexpected cover request")
			return art.Reply{}, nil
		}
	}
	startDiscovery(h)
	h.must(h.step())
	h.artwork("card-1", "one", testLogo)
	h.drain()
	h.artwork("card-1", "one", testCover)
	if !slices.Equal(calls, []string{"musicbrainz", "caa", "itunes"}) || len(h.remote.history) != 2 {
		t.Fatalf("fallback: calls=%v publishes=%d", calls, len(h.remote.history))
	}
}

func TestCutover_RefusedPacingWriteStopsRequest(t *testing.T) {
	h := newCutover(t)
	h.art = discoverySettings(true, caaRoute)
	calls := 0
	h.ArtFetch = func(_, _ string) (art.Reply, error) {
		calls++
		return discoveryReply(), nil
	}
	startDiscovery(h)
	h.store.failSet = catalogKey
	if err := h.step(); !errors.Is(err, errStore) || calls != 0 {
		t.Fatalf("catalog write refused: requests=%d err=%v", calls, err)
	}
	h.artwork("card-1", "one", testLogo)
}

func TestCutover_PacingWriteRechecksDiscoveryPermission(t *testing.T) {
	h := newCutover(t)
	h.art = discoverySettings(true, caaRoute)
	h.ArtFetch = func(_, _ string) (art.Reply, error) {
		t.Fatal("sent discovery after policy changed")
		return art.Reply{}, nil
	}
	startDiscovery(h)
	h.store.onCatalogSave = func() { h.art.Catalog.CAAFindUntagged = false }
	h.drain()
	h.artwork("card-1", "one", testLogo)
}

type catalogQuotaKV struct{ KV }

func (s catalogQuotaKV) Set(key string, b []byte) error {
	if key == catalogKey && bytes.Contains(b, []byte(`"entries"`)) {
		return errStore
	}
	return s.KV.Set(key, b)
}

func TestCutover_RefusedObservationKeepsProviderCooldown(t *testing.T) {
	h := newCutover(t)
	h.KV = catalogQuotaKV{h.KV}
	h.art = discoverySettings(true, caaRoute)
	calls := 0
	h.ArtFetch = func(_, _ string) (art.Reply, error) {
		calls++
		return art.Reply{Status: 503, Headers: map[string]string{"retry-after": "30"}}, nil
	}
	startDiscovery(h)
	if err := h.step(); !errors.Is(err, errStore) || calls != 1 {
		t.Fatalf("catalog result refused: requests=%d err=%v", calls, err)
	}
	h.advance(2)
	next := releaseReport("playing", "two")
	next.Track.RGID, next.Track.Album = "", "Different album"
	h.must(h.PlaybackReport("u", h.now.Unix(), next))
	h.drain()
	if calls != 1 {
		t.Fatalf("throttled catalog requests: %d", calls)
	}
	var snapshot struct {
		Cooldowns map[string]int64
		Entries   []art.CatalogEvidence
	}
	if err := json.Unmarshal(h.store.rows[catalogKey], &snapshot); err != nil ||
		snapshot.Cooldowns["musicbrainz"] != 131_500 || len(snapshot.Entries) != 0 {
		t.Fatalf("deadline-only write: %+v err=%v", snapshot, err)
	}
}

func TestCutover_DiscoveryRequiresCurrentPlayForFront(t *testing.T) {
	for _, change := range []string{"pause", "skip", "disabled"} {
		t.Run(change, func(t *testing.T) {
			h := newCutover(t)
			h.art = discoverySettings(true, caaRoute)
			calls := 0
			h.ArtFetch = func(_, _ string) (art.Reply, error) {
				if calls++; calls != 1 {
					t.Fatal("stale discovery sent another request")
				}
				return discoveryReply(), nil
			}
			startDiscovery(h)
			h.must(h.step())
			h.nextOn(artQueue, "u")
			h.advance(1)
			switch change {
			case "pause":
				h.release("u", "paused", "one")
			case "skip":
				next := releaseReport("playing", "two")
				next.Track.RGID, next.Track.Album = "", ""
				h.must(h.PlaybackReport("u", h.now.Unix(), next))
			case "disabled":
				h.art.Catalog.CAAFindUntagged = false
			}
			h.drain()
			if calls != 1 || h.store.rows["v2:w:a:u"] != nil {
				t.Fatal("stale discovery woke the publisher")
			}
		})
	}
}

func TestCutover_DisabledDiscoveryDropsInFlightFront(t *testing.T) {
	h := newCutover(t)
	h.art = discoverySettings(true, caaRoute)
	head := 0
	h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
		if method == "HEAD" && endpoint == testFront {
			head++
			h.art.Catalog.CAAFindUntagged = false
			return frontReply(method, endpoint)
		}
		return discoveryReply(), nil
	}
	startDiscovery(h)
	h.drain()
	h.artwork("card-1", "one", testLogo)
	if head != 1 || h.store.rows["v2:w:a:u"] != nil || h.store.rows[artPrefix+"u"] != nil ||
		bytes.Contains(h.store.rows[catalogKey], []byte(testFront)) {
		t.Fatal("late cover escaped disabled discovery")
	}
}

func TestCutover_CAADoesNotSearchWithoutOptInOrWithTag(t *testing.T) {
	for _, tagged := range []bool{false, true} {
		name := "opt-out"
		if tagged {
			name = "tagged"
		}
		t.Run(name, func(t *testing.T) {
			h := newCutover(t)
			h.art = discoverySettings(true, caaRoute)
			h.art.Catalog.CAAFindUntagged = tagged
			calls, image := 0, testLogo
			h.ArtFetch = func(method, endpoint string) (art.Reply, error) {
				calls++
				if !tagged || method != "HEAD" || endpoint != testFront {
					t.Fatal("unexpected artwork lookup")
				}
				return frontReply(method, endpoint)
			}
			h.must(h.Start())
			h.drain()
			h.advance(1)
			r := releaseReport("playing", "one")
			want := 1
			if tagged {
				image = testFront
			} else {
				r.Track.RGID = ""
				want = 0
			}
			h.must(h.PlaybackReport("u", h.now.Unix(), r))
			h.drain()
			h.artwork("card-1", "one", image)
			if calls != want {
				t.Fatalf("artwork lookups: %d", calls)
			}
		})
	}
}

func TestCutover_BlockedDiscoveryDoesNotHoldNextPlay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCutover(t)
		h.art = discoverySettings(true, caaRoute)
		entered, release := make(chan struct{}), make(chan struct{})
		h.ArtFetch = func(method, _ string) (art.Reply, error) {
			if method != "GET" {
				return art.Reply{}, errors.New("unexpected artwork request")
			}
			close(entered)
			<-release
			return discoveryReply(), nil
		}
		startDiscovery(h)
		done := make(chan error, 1)
		go func() { done <- h.step() }()
		<-entered
		h.advance(1)
		next := releaseReport("playing", "two")
		next.Track.RGID, next.Track.Album = "", ""
		err := h.PlaybackReport("u", h.now.Unix(), next)
		if err == nil && len(h.pending) != 0 {
			err = h.step()
		}
		got := h.remote.visible["card-1"].card
		close(release)
		h.must(<-done)
		h.must(err)
		if got.Details != "two" || got.LargeImage != testLogo {
			t.Fatalf("fallback during lookup: %+v", got)
		}
		if h.store.rows["v2:w:a:u"] != nil || h.store.rows[artPrefix+"u"] != nil {
			t.Fatal("old search changed the new play")
		}
	})
}

func discoverySettings(share bool, providers ...string) ArtSettings {
	return ArtSettings{
		Policy:  ArtPolicy{Providers: providers, SharePublic: share},
		Catalog: art.CatalogInputs{CAAFindUntagged: true}, Fallback: testLogo,
	}
}

func startDiscovery(h *cutoverRig) {
	h.t.Helper()
	h.must(h.Start())
	h.drain()
	h.advance(1)
	r := releaseReport("playing", "one")
	r.Track.RGID = ""
	h.must(h.PlaybackReport("u", h.now.Unix(), r))
	h.nextOn(publishLane("u"), "u")
	h.must(h.step())
	h.artwork("card-1", "one", testLogo)
	h.nextOn(artQueue, "u")
}

func discoveryReply() art.Reply {
	return art.Reply{Status: 200, Body: []byte(`{"count":1,"release-groups":[
		{"id":"` + testGroup + `","title":"Album","artist-credit":[{"name":"Album Artist"}]}]}`)}
}

func TestCutover_ResumeIgnoresMemoFromInterruptedSave(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{"itunes"}}, Fallback: testLogo}
	requests := 0
	h.ArtFetch = func(string, string) (art.Reply, error) {
		requests++
		return searchReply(), nil
	}
	h.store.beforeArtSave = func() {
		h.store.beforeArtSave = nil
		h.advance(1)
		h.release("u", "paused", "one")
		h.nextOn(publishLane("u"), "u")
		h.must(h.step())
		if len(h.remote.visible) != 0 {
			t.Fatal("pause left a visible card")
		}
		h.advance(1)
		h.release("u", "playing", "one")
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.must(h.step())
	h.must(h.step())
	m, err := (runtimeStore{h.KV}).art("u")
	if err != nil || m.For.PlaySeq != 1 || h.intentRecord().PlaySeq != 3 || h.store.rows["v2:w:a:u"] != nil {
		t.Fatalf("interrupted save: memo play=%d current=%d err=%v", m.For.PlaySeq, h.intentRecord().PlaySeq, err)
	}
	h.nextOn(publishLane("u"), "u")
	h.must(h.step())
	h.artwork("card-3", "one", testLogo)
	h.drain()
	h.artwork("card-3", "one", testCover)
	if requests != 2 || h.ownerRecord().Active.Revision != 1 || h.renewals != 1 {
		t.Fatalf("resumed play: lookups=%d renewals=%d", requests, h.renewals)
	}
}

func TestCutover_SharingRevokedDuringLookup(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute}, SharePublic: true}, Fallback: testLogo}
	h.ArtFetch = func(method, url string) (art.Reply, error) {
		h.art.Policy.SharePublic = false
		return frontReply(method, url)
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "one", testLogo)
	if h.store.rows[catalogKey] != nil || h.store.rows[artPrefix+"u"] != nil || len(h.remote.history) != 1 {
		t.Fatal("cover crossed the changed sharing policy")
	}
}

func TestCutover_RebindIgnoresSavedCover(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{"itunes"}}, Fallback: testLogo}
	h.ArtFetch = func(string, string) (art.Reply, error) { return searchReply(), nil }
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "one", testCover)
	memo := bytes.Clone(h.store.rows[artPrefix+"u"])
	h.ReadBindings = func() (auth.Bindings, error) {
		return auth.ParseBindings(`[{"username":"u","token":"replacement"}]`, "app"), nil
	}
	h.must(h.Execute(publishLane("u"), []byte("u")))
	o := h.ownerRecord().Active
	h.artwork(o.Handle, "one", testLogo)
	if o.Revision != 2 || h.intentRecord().PlaySeq != 1 || len(memo) == 0 || !bytes.Equal(memo, h.store.rows[artPrefix+"u"]) {
		t.Fatal("rebind lost its revision fence or changed playback")
	}
}

func TestCutover_RetryKeepsLowerCoverUntilUpgrade(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute, "itunes"}, SharePublic: true}, Fallback: testLogo}
	front, search := 0, 0
	h.ArtFetch = func(method, url string) (art.Reply, error) {
		switch {
		case method == "HEAD" && url == testFront:
			front++
			if front == 1 {
				return art.Reply{Status: 429, Headers: map[string]string{"retry-after": "20"}}, nil
			}
			return frontReply(method, url)
		case method == "GET" && strings.HasPrefix(url, "https://itunes.apple.com/search?"):
			search++
			return searchReply(), nil
		default:
			t.Fatal("unexpected metadata request")
			return art.Reply{}, nil
		}
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.must(h.step())
	h.artwork("card-1", "one", testLogo)
	h.must(h.step())
	if front != 1 || search != 0 || len(h.remote.history) != 1 {
		t.Fatalf("first art turn: front=%d search=%d publishes=%d", front, search, len(h.remote.history))
	}
	h.drain()
	first := h.artwork("card-1", "one", testCover)
	memo := h.store.rows[artPrefix+"u"]
	if h.store.artTTL != 60 || !bytes.Contains(memo, []byte(testCover)) || bytes.Contains(h.store.rows[catalogKey], []byte(testCover)) {
		t.Fatal("display-only result escaped its current play")
	}
	h.advance(19)
	r := releaseReport("playing", "one")
	r.PositionMs = 19_000
	h.must(h.PlaybackReport("u", h.now.Unix(), r))
	if slices.ContainsFunc(h.pending, func(task cutoverTask) bool { return task.queue == artQueue }) {
		t.Fatalf("progress queued an early retry: %v", h.pending)
	}
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.nextOn(scanQueue, scanPayload)
	h.must(h.step())
	if slices.ContainsFunc(h.pending, func(task cutoverTask) bool { return task.queue == artQueue }) {
		t.Fatalf("scan queued an early retry: %v", h.pending)
	}
	h.drain()
	if front != 1 || search != 1 || len(h.remote.history) != 2 {
		t.Fatalf("waiting on retry: front=%d search=%d publishes=%d", front, search, len(h.remote.history))
	}
	h.advance(1)
	h.tick()
	got := h.artwork("card-1", "one", testFront)
	if front != 2 || search != 1 || h.renewals != 1 || got.Start != first.Start || got.End != first.End {
		t.Fatal("retry missed the current card or moved its progress clock")
	}
}

func TestCutover_BlockedArtDoesNotHoldEitherClear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCutover(t)
		h.ReadBindings = func() (auth.Bindings, error) {
			return auth.ParseBindings(`[{"username":"u","token":"seed"},{"username":"v","token":"other"}]`, "app"), nil
		}
		h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{caaRoute}, SharePublic: true}, Fallback: testLogo}
		started, release := make(chan struct{}), make(chan struct{})
		h.ArtFetch = func(method, url string) (art.Reply, error) {
			close(started)
			<-release
			return frontReply(method, url)
		}
		h.must(h.Start())
		h.drain()
		h.advance(1)
		h.must(h.play("playing", "phone", "other track"))
		h.must(h.PlaybackReport("v", h.now.Unix(), cutoverReport("playing", "phone", "two")))
		h.nextOn(publishLane("u"), "u")
		h.must(h.step())
		h.nextOn(publishLane("v"), "v")
		h.must(h.step())
		h.artwork("card-1", "other track", testLogo)
		h.artwork("card-2", "two", testLogo)
		h.advance(1)
		h.release("u", "playing", "three")
		h.nextOn(artQueue, "u")
		done := make(chan error, 1)
		go func() { done <- h.step() }()
		<-started
		h.advance(1)
		h.release("u", "paused", "three")
		h.must(h.PlaybackReport("v", h.now.Unix(), cutoverReport("paused", "phone", "two")))
		h.drain()
		intent, owner := h.store.rows[IntentPrefix+"u"], h.store.rows[OwnerPrefix+"u"]
		if publishLane("u") == publishLane("v") || len(h.remote.visible) != 0 || len(h.remote.history) != 4 ||
			h.ownerRecord().Active.Handle != "" || h.intentRecord().Playing {
			t.Error("clear waited for the catalog")
		}
		close(release)
		h.must(<-done)
		if len(h.pending) != 0 || len(h.remote.history) != 4 || h.store.rows[artPrefix+"u"] != nil ||
			h.store.rows[catalogKey] == nil || !bytes.Equal(intent, h.store.rows[IntentPrefix+"u"]) ||
			!bytes.Equal(owner, h.store.rows[OwnerPrefix+"u"]) {
			t.Fatal("late public art touched the paused listener")
		}
	})
}

func TestCutover_LateDisplayCoverLosesAuthority(t *testing.T) {
	for _, change := range []string{"skip", "revoke", "rebind", "key change"} {
		t.Run(change, func(t *testing.T) {
			h := newCutover(t)
			h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{"lastfm"}}, Fallback: testLogo}
			h.art.Catalog.LastFMKey = "fixture-key"
			bindings := auth.ParseBindings(`[{"username":"u","token":"seed"}]`, "app")
			h.ReadBindings = func() (auth.Bindings, error) { return bindings, nil }
			h.ArtFetch = func(string, string) (art.Reply, error) {
				switch change {
				case "skip":
					h.advance(1)
					h.must(h.play("playing", "phone", "two"))
				case "revoke":
					h.granted = false
				case "rebind":
					bindings = auth.ParseBindings(`[{"username":"u","token":"replacement"}]`, "app")
				case "key change":
					h.art.Catalog.LastFMKey = "replacement-key"
				}
				return art.Reply{Status: 200, Body: []byte(`{"album":{"artist":"Album Artist","name":"Album","image":[{"#text":"` + testCover + `"}]}}`)}, nil
			}
			h.must(h.Start())
			h.drain()
			h.advance(1)
			h.release("u", "playing", "one")
			h.must(h.step())
			h.artwork("card-1", "one", testLogo)
			owner := bytes.Clone(h.store.rows[OwnerPrefix+"u"])
			h.must(h.step())
			if h.store.rows[artPrefix+"u"] != nil || h.store.rows[catalogKey] != nil || h.store.rows["v2:w:a:u"] != nil ||
				!bytes.Equal(owner, h.store.rows[OwnerPrefix+"u"]) || len(h.remote.history) != 1 {
				t.Fatalf("late cover: memo=%v catalog=%v wake=%v owner changed=%v requests=%d",
					h.store.rows[artPrefix+"u"] != nil, h.store.rows[catalogKey] != nil, h.store.rows["v2:w:a:u"] != nil,
					!bytes.Equal(owner, h.store.rows[OwnerPrefix+"u"]), len(h.remote.history))
			}
			h.ArtFetch = nil
			h.tick()
			switch change {
			case "skip":
				h.artwork("card-1", "two", testLogo)
			case "revoke":
				if len(h.remote.visible) != 0 || h.ownerRecord().Active.Handle != "" {
					t.Fatal("revoked grant left a card up")
				}
			case "rebind":
				o := h.ownerRecord().Active
				if len(h.remote.visible) != 1 || h.remote.visible[o.Handle].card.LargeImage != testLogo ||
					o.Revision != 2 || o.Login.Refresh != "rotated-replacement" {
					t.Fatal("art crossed the binding change")
				}
			case "key change":
				h.artwork("card-1", "one", testLogo)
			}
		})
	}
}

func TestCutover_NativeArtStaysBehindPermission(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{art.NativeProvider}, SharePublic: true}, Fallback: testLogo, NativeRevision: "fixture-grant"}
	signs := 0
	const signed = "https://images.test/cover?sig=fixture"
	h.art.ReadNative = func(user, id string) (art.NativeReference, error) {
		signs++
		if user != "u" || id != "one" {
			return art.NativeReference{}, errors.New("incorrect native art lookup")
		}
		return art.NativeReference{URL: signed, Cover: art.CoverPresent}, nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "one", testLogo)
	if signs != 0 {
		t.Fatal("native route signed without permission")
	}
	h.art.Policy.AllowNative = true
	h.tick()
	h.artwork("card-1", "one", signed)
	h.advance(1)
	h.release("u", "playing", "one")
	h.tick()
	if signs != 1 || h.store.rows[catalogKey] != nil || h.ownerRecord().Active.LastCard.LargeImage != signed {
		t.Fatalf("native memo: lookups=%d", signs)
	}
}

func TestCutover_NativeArtRetriesAnUnresolvedCover(t *testing.T) {
	h := newCutover(t)
	h.art = ArtSettings{Policy: ArtPolicy{Providers: []string{art.NativeProvider}, AllowNative: true}, Fallback: testLogo, NativeRevision: "resolved-cover"}
	calls := 0
	const signed = "https://images.test/cover?sig=fixture"
	h.art.ReadNative = func(_, _ string) (art.NativeReference, error) {
		calls++
		if calls == 1 {
			return art.NativeReference{Cover: art.CoverUnknown}, nil
		}
		return art.NativeReference{URL: signed, Cover: art.CoverPresent}, nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.release("u", "playing", "one")
	h.drain()
	h.artwork("card-1", "one", testLogo)
	h.advance(14)
	h.tick()
	if calls != 1 {
		t.Fatalf("native art retried early: %d", calls)
	}
	h.advance(1)
	h.tick()
	h.artwork("card-1", "one", signed)
	if calls != 2 || len(h.remote.history) != 2 {
		t.Fatalf("native retry: lookups=%d requests=%d", calls, len(h.remote.history))
	}
}
