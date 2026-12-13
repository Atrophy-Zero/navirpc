package art

import (
	"encoding/json"
	"testing"
)

const audioDBTestCover = "https://r2.theaudiodb.com/images/media/album/thumb/cover-1.jpg"

func TestAudioDB_FreeKeyAndPacing(t *testing.T) {
	req := PrepareCatalog(AudioDBProvider, Meta{Artist: "guest", AlbumArtist: "Band", Album: "Record"}, CatalogInputs{})
	obs := req.Resolve(func(method, endpoint string) (Reply, error) {
		if method != "GET" || endpoint != "https://www.theaudiodb.com/api/v1/json/123/searchalbum.php?a=Record&s=Band" {
			t.Fatalf("unexpected album search: %s", method)
		}
		return audioDBReply(audioDBTestCover), nil
	})
	if got := obs.Result(); got.State != Hit || got.URL != audioDBTestCover || !obs.Shareable() {
		t.Fatalf("cover: %+v", got)
	}
	var cache CatalogCache
	saved, err := cache.Record(obs.WithSharing(true), 1_000)
	if err != nil {
		t.Fatal(err)
	}
	cache, err = DecodeCatalogCache(saved)
	if err != nil {
		t.Fatal(err)
	}
	other := PrepareCatalog(AudioDBProvider, Meta{Artist: "Band", Album: "Different record"}, CatalogInputs{})
	if got := cache.Plan([]CatalogSlot{sharedSlot(req)}, 2_999, ""); got.Image != audioDBTestCover || got.LookupIndex != -1 {
		t.Fatalf("cached cover during pacing: %+v", got)
	}
	if got := cache.Plan([]CatalogSlot{sharedSlot(other)}, 2_999, ""); got.LookupIndex != -1 || got.RecheckMs != 3_000 {
		t.Fatalf("second album during pacing: %+v", got)
	}
	if got := cache.Plan([]CatalogSlot{sharedSlot(other)}, 3_000, ""); got.LookupIndex != 0 {
		t.Fatalf("second album after pacing: %+v", got)
	}
}

func TestAudioDB_RejectedKeyOnlyPaces(t *testing.T) {
	m := Meta{Artist: "Band", Album: "Record"}
	bad := PrepareCatalog(AudioDBProvider, m, CatalogInputs{AudioDBKey: "fixture"})
	obs := bad.Resolve(func(_, _ string) (Reply, error) { return Reply{Status: 404}, nil })
	var cache CatalogCache
	if _, err := cache.Record(obs.WithSharing(true), 1_000); err != nil {
		t.Fatal(err)
	}
	next := []CatalogSlot{sharedSlot(PrepareCatalog(AudioDBProvider, m, CatalogInputs{}))}
	if got := cache.Plan(next, 2_999, ""); got.LookupIndex >= 0 || got.RecheckMs != 3_000 {
		t.Fatalf("pacing: %+v", got)
	}
	if got := cache.Plan(next, 3_000, ""); got.LookupIndex != 0 {
		t.Fatalf("replacement: %+v", got)
	}
}

func TestAudioDB_ThrottlingLeavesOtherProviderDue(t *testing.T) {
	for _, tt := range []struct {
		name  string
		reply Reply
		due   int64
	}{
		{"no header", Reply{Status: 429}, 61_000},
		{"longer hint", Reply{Status: 429, Headers: map[string]string{"retry-after": "75"}}, 76_000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := PrepareCatalog(AudioDBProvider, Meta{Artist: "Band", Album: "Record"}, CatalogInputs{})
			var cache CatalogCache
			recordCatalog(t, &cache, req, 1_000, tt.reply)
			m := Meta{Artist: "Band", Album: "Different record"}
			slots := []CatalogSlot{sharedSlot(PrepareCatalog(AudioDBProvider, m, CatalogInputs{})), sharedSlot(PrepareCatalog("itunes", m, CatalogInputs{}))}
			if got := cache.Plan(slots, tt.due-1, ""); got.LookupIndex != 1 || got.RecheckMs != tt.due {
				t.Fatalf("throttled provider: %+v", got)
			}
		})
	}
}

func TestAudioDB_EmptyAndBrokenThumbnails(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want       Outcome
	}{
		{"no albums", `{"album":null}`, Miss},
		{"no image", `{"album":[{"strArtist":"Band","strAlbum":"Record","strAlbumThumb":null}]}`, Miss},
		{"missing field", `{"album":[{"strArtist":"Band","strAlbum":"Record"}]}`, Temporary},
		{"malformed image", `{"album":[{"strArtist":"Band","strAlbum":"Record","strAlbumThumb":"not a URL"}]}`, Temporary},
		{"unknown response", `{"error":"unavailable"}`, Temporary},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := audioDBCover(Reply{Status: 200, Body: []byte(tt.body)}, "Band", "Record"); got.State != tt.want {
				t.Fatalf("thumbnail: %+v", got)
			}
		})
	}
}

func TestAudioDB_OnlyPublicThumbsCanBeShared(t *testing.T) {
	req := PrepareCatalog(AudioDBProvider, Meta{Artist: "Band", Album: "Record"}, CatalogInputs{})
	for _, image := range []string{audioDBTestCover + "?token=fixture", "https://r2.theaudiodb.com/unrelated/cover.jpg"} {
		obs := req.Resolve(func(_, _ string) (Reply, error) { return audioDBReply(image), nil })
		e := obs.Evidence(CatalogEvidence{}, 1_000)
		if e.State != Hit || e.URL != image || obs.Shareable() {
			t.Fatalf("play-local cover: %+v", e)
		}
		b, err := json.Marshal(catalogSnapshot{Version: catalogCacheVersion, Entries: []CatalogEvidence{e}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeCatalogCache(b); err == nil {
			t.Fatal("restored an unqualified cover")
		}
	}
}

func audioDBReply(image string) Reply {
	return Reply{Status: 200, Body: []byte(`{"album":[{"strArtist":"Band","strAlbum":"Record","strAlbumThumb":"` + image + `"}]}`)}
}
