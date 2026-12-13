package art

import (
	"net/url"
	"testing"
)

func TestMusicBrainz_DoesNotChooseBetweenWeezerAlbums(t *testing.T) {
	req := PrepareCAADiscovery(Meta{Artist: "Weezer", Album: "Weezer"}, CatalogInputs{CAAFindUntagged: true})
	obs := req.Resolve(func(_, _ string) (Reply, error) {
		return Reply{Status: 200, Body: []byte(`{"count":2,"release-groups":[
			{"id":"c7b245c9-8099-32ea-af95-893acedde2cf","title":"Weezer","score":100,"artist-credit":[{"name":"Weezer"}]},
			{"id":"1a5ae023-9cd4-431d-8176-d93515e63549","title":"Weezer","score":100,"artist-credit":[{"name":"Weezer"}]}]}`)}, nil
	})
	if got := obs.Result(); got.State != Miss || got.ReleaseGroupID != "" || got.URL != "" {
		t.Fatalf("ambiguous cover: %+v", got)
	}
}

func TestMusicBrainz_MissingJoinphraseCannotMatchAnotherArtist(t *testing.T) {
	reply := Reply{Status: 200, Body: []byte(`{"count":1,"release-groups":[{
		"id":"c7b245c9-8099-32ea-af95-893acedde2cf","title":"Record","artist-credit":[{"name":"A"},{"name":"B"}]}]}`)}
	if got := matchReleaseGroup(reply, "AB", "Record"); got.State != Temporary || got.ReleaseGroupID != "" {
		t.Fatalf("incomplete artist credit: %+v", got)
	}
	reply.Body = []byte(`{"count":1,"release-groups":[{
		"id":"c7b245c9-8099-32ea-af95-893acedde2cf","title":"Record","artist-credit":[{"name":"A","joinphrase":" & "},{"name":"B"}]}]}`)
	if got := matchReleaseGroup(reply, "A & B", "Record"); got.State != Hit ||
		got.ReleaseGroupID != "c7b245c9-8099-32ea-af95-893acedde2cf" {
		t.Fatalf("complete artist credit: %+v", got)
	}
}

func TestMusicBrainz_EscapesSearchPhrases(t *testing.T) {
	req := PrepareCAADiscovery(Meta{Artist: `A\B`, Album: `"Title"`}, CatalogInputs{CAAFindUntagged: true})
	calls := 0
	obs := req.Resolve(func(method, endpoint string) (Reply, error) {
		calls++
		u, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if method != "GET" || u.Host != "musicbrainz.org" || u.Path != "/ws/2/release-group/" ||
			q.Get("query") != `releasegroup:"\"Title\"" AND artist:"A\\B"` || q.Get("limit") != "8" {
			t.Fatalf("search: %s %s", method, u)
		}
		return Reply{Status: 200, Body: []byte(`{"count":0,"release-groups":[]}`)}, nil
	})
	if calls != 1 || obs.Result().State != Miss {
		t.Fatalf("empty search: calls=%d result=%+v", calls, obs.Result())
	}
	if names, err := ParseProviders(`["musicbrainz"]`, true, nil); err == nil || len(names) != 0 {
		t.Fatalf("internal source in provider list: %v", names)
	}
}

func TestMusicBrainz_ThrottleDoesNotHoldTaggedCAA(t *testing.T) {
	in := CatalogInputs{CAAFindUntagged: true}
	first := PrepareCAADiscovery(Meta{Artist: "Band", Album: "One"}, in)
	var cache CatalogCache
	recordCatalog(t, &cache, first, 1_000, Reply{Status: 503, Headers: map[string]string{"retry-after": "30"}})
	second := CatalogSlot{Discovery: PrepareCAADiscovery(Meta{Artist: "Band", Album: "Two"}, in), Share: true}
	tagged := sharedSlot(PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, in))
	if got := cache.Plan([]CatalogSlot{second, tagged}, 30_999, cacheFallback); got.LookupIndex != 1 || got.RecheckMs != 31_000 {
		t.Fatalf("throttled search: %+v", got)
	}
	if got := cache.Plan([]CatalogSlot{second}, 31_000, cacheFallback); got.LookupIndex != 0 {
		t.Fatalf("search after cooldown: %+v", got)
	}
	if rows := cache.data.Entries; len(rows) != 1 || rows[0].State != Temporary {
		t.Fatalf("search evidence: %+v", rows)
	}
}
