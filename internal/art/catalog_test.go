package art

import (
	"errors"
	"testing"
	"time"
)

const (
	frontGroup = "48140466-cff6-3222-bd55-63c27e43190d"
	frontURL   = "https://coverartarchive.org/release-group/" + frontGroup + "/front"
)

func TestCatalog_AdvancesWithoutFetchingPixels(t *testing.T) {
	m := Meta{RGID: frontGroup, AlbumArtist: "Air & Co", Artist: "Guest", Album: "Blue"}
	n := 0
	fetch := func(method, endpoint string) (Reply, error) {
		n++
		switch {
		case n == 1 && method == "HEAD" && endpoint == frontURL:
			return Reply{Status: 404}, nil
		case n == 2 && method == "GET" && endpoint == "https://itunes.apple.com/search?entity=album&limit=5&media=music&term=Air+%26+Co+Blue":
			return Reply{Status: 200, Body: []byte(`{"results":[
				{"artistName":"Air & Co","collectionName":"Blue (Deluxe Edition)","artworkUrl100":"https://cdn.test/d.jpg"},
				{"artistName":"Air","collectionName":"Blue","artworkUrl100":"https://cdn.test/no.jpg"},
				{"artistName":"Air & Co","collectionName":"Blue","artworkUrl100":"https://cdn.test/100x100bb.jpg"},
				{"artistName":"Air & Co","collectionName":"Blue","artworkUrl100":"https://cdn.test/later.jpg"}]}`)}, nil
		default:
			t.Fatalf("unexpected fetch: %s %s", method, endpoint)
			return Reply{}, nil
		}
	}
	if got := PrepareCatalog("coverartarchive", m, CatalogInputs{}).Resolve(fetch).Result(); got.State != Miss {
		t.Fatalf("missing front: %+v", got)
	}
	if got := PrepareCatalog("itunes", m, CatalogInputs{}).Resolve(fetch).Result(); got != (Result{State: Hit, URL: "https://cdn.test/100x100bb.jpg"}) {
		t.Fatalf("catalog match: %+v", got)
	}
}

func TestCAA_FrontEvidence(t *testing.T) {
	at := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		reply Reply
		want  Result
	}{
		{"redirect", Reply{Status: 307, Headers: map[string]string{"location": "/thumb.jpg"}}, Result{State: Hit, URL: frontURL}},
		{"bad redirect", Reply{Status: 307, Headers: map[string]string{"location": "https:///thumb.jpg"}}, Result{State: Temporary}},
		{"direct image", Reply{Status: 200, Headers: map[string]string{"content-type": "Image/JPEG"}}, Result{State: Hit, URL: frontURL}},
		{"direct html", Reply{Status: 200, Headers: map[string]string{"content-type": "text/html"}}, Result{State: Temporary}},
		{"gone", Reply{Status: 410}, Result{State: Miss}},
		{"unavailable", Reply{Status: 503, At: at, Headers: map[string]string{"retry-after": "Sat, 12 Dec 2026 00:00:41 GMT"}}, Result{State: Temporary, WaitMs: 41_000}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := PrepareCatalog("coverartarchive", Meta{RGID: frontGroup}, CatalogInputs{}).
				Resolve(func(string, string) (Reply, error) { return tt.reply, nil }).Result()
			if got != tt.want {
				t.Fatalf("front evidence: %+v", got)
			}
		})
	}
	if got := PrepareCatalog("coverartarchive", Meta{RGID: "bogus"}, CatalogInputs{}).Resolve(nil).Result(); got.State != Miss {
		t.Fatalf("bad RGID: %+v", got)
	}
}

func TestITunes_MissVersusTemporary(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want Outcome
	}{
		{"missing array", `{}`, Temporary},
		{"bad JSON", `{"results":[`, Temporary},
		{"incomplete row", `{"results":[{}]}`, Temporary},
		{"missing image field", `{"results":[{"artistName":"Air","collectionName":"Blue"}]}`, Temporary},
		{"empty array", `{"results":[]}`, Miss},
		{"lookalikes", `{"results":[
			{"artistName":"Air Supply","collectionName":"Blue","artworkUrl100":"https://cdn.test/no.jpg"},
			{"artistName":"Air","collectionName":"Blue Train","artworkUrl100":"https://cdn.test/no.jpg"},
			{"artistName":"Air","collectionName":"Blue","artworkUrl100":"http://cdn.test/insecure.jpg"}]}`, Miss},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{}).Resolve(func(string, string) (Reply, error) {
				return Reply{Status: 200, Body: []byte(tt.body)}, nil
			}).Result()
			if got.State != tt.want || got.URL != "" {
				t.Fatalf("search result: %+v", got)
			}
		})
	}
}

func TestITunes_StorefrontChangesRequestAndKey(t *testing.T) {
	m := Meta{Artist: "Air", Album: "Blue"}
	request := func(s string) CatalogRequest {
		return PrepareCatalog("itunes", m, CatalogInputs{ITunesStorefront: s})
	}
	legacy := request("")
	gb := request(" gb ")
	us := request("US")
	const legacyKey = "itunes:d2bdb130b5c06c570fe8942469a2f263a7131a1d4d7fdc89ba5097d72d0d0910"
	if legacy.key != legacyKey ||
		gb.key != request("GB").key || gb.key == legacy.key || gb.key == us.key {
		t.Fatal("storefront keys lost their scope")
	}
	gb.Resolve(func(method, endpoint string) (Reply, error) {
		if method != "GET" || endpoint != "https://itunes.apple.com/search?country=GB&entity=album&limit=5&media=music&term=Air+Blue" {
			t.Fatalf("storefront request: %s %s", method, endpoint)
		}
		return Reply{Status: 200, Body: []byte(`{"results":[]}`)}, nil
	})
	if got := request("UK&").Resolve(func(string, string) (Reply, error) {
		t.Fatal("invalid storefront sent a request")
		return Reply{}, nil
	}).Result(); got.State != Unavailable {
		t.Fatalf("invalid storefront: %+v", got)
	}
}

func TestITunes_MatchesStackedEditionLabels(t *testing.T) {
	const image = "https://cdn.test/cover.jpg"
	req := PrepareCatalog("itunes", Meta{Artist: "Cocteau Twins", Album: "Blue Bell Knoll"}, CatalogInputs{})
	got := req.Resolve(func(string, string) (Reply, error) {
		return Reply{Status: 200, Body: []byte(`{"results":[{"artistName":"Cocteau Twins","collectionName":"Blue Bell Knoll (Remastered) [Remastered]","artworkUrl100":"` + image + `"}]}`)}, nil
	}).Result()
	if got != (Result{State: Hit, URL: image}) {
		t.Fatalf("stacked edition labels: %+v", got)
	}
}

func TestITunes_KeepsCredibleMatchWithIncompleteRows(t *testing.T) {
	const image = "https://cdn.test/cover.jpg"
	req := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{})
	got := req.Resolve(func(string, string) (Reply, error) {
		return Reply{Status: 200, Body: []byte(`{"results":[null,{"artistName":"Air","collectionName":"Blue","artworkUrl100":"` + image + `"},{"collectionName":2}]}`)}, nil
	}).Result()
	if got != (Result{State: Hit, URL: image}) {
		t.Fatalf("credible search result: %+v", got)
	}
}

func TestLastFM_ReturnsMatchingCover(t *testing.T) {
	fetch := func(method, endpoint string) (Reply, error) {
		if method != "GET" || endpoint != "https://ws.audioscrobbler.com/2.0/?album=Blue&api_key=synthetic&artist=Air&format=json&method=album.getInfo" {
			t.Fatal("unexpected last.fm request")
		}
		return Reply{Status: 200, Body: []byte(`{"album":{"artist":"AIR","name":"Blue (Remastered)","image":[null,
			{"#text":"https://cdn.test/cover.jpg","size":"large"},
			{"#text":1},
			{"#text":"https://cdn.test/2a96cbd8b46e442fc41c2b86b821562f.png","size":"mega"}]}}`)}, nil
	}
	got := PrepareCatalog("lastfm", Meta{AlbumArtist: "Air", Artist: "Guest", Album: "Blue"}, CatalogInputs{LastFMKey: "synthetic"}).
		Resolve(fetch).Result()
	if got != (Result{State: Hit, URL: "https://cdn.test/cover.jpg"}) {
		t.Fatalf("last.fm match: %+v", got)
	}
}

func TestLastFM_OnlyAlbumEvidenceCanMiss(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   Result
	}{
		{"no cover", 200, `{"album":{"artist":"Air","name":"Blue","image":[{"#text":""}]}}`, Result{State: Miss}},
		{"empty array", 200, `{"album":{"artist":"Air","name":"Blue","image":[]}}`, Result{State: Miss}},
		{"placeholder only", 200, `{"album":{"artist":"Air","name":"Blue","image":[{"#text":"https://cdn.test/2a96cbd8b46e442fc41c2b86b821562f.png"}]}}`, Result{State: Miss}},
		{"missing array", 200, `{"album":{"artist":"Air","name":"Blue"}}`, Result{State: Temporary}},
		{"null array", 200, `{"album":{"artist":"Air","name":"Blue","image":null}}`, Result{State: Temporary}},
		{"null row", 200, `{"album":{"artist":"Air","name":"Blue","image":[null]}}`, Result{State: Temporary}},
		{"missing image text", 200, `{"album":{"artist":"Air","name":"Blue","image":[{"size":"large"}]}}`, Result{State: Temporary}},
		{"null image text", 200, `{"album":{"artist":"Air","name":"Blue","image":[{"#text":null},{"#text":""}]}}`, Result{State: Temporary}},
		{"wrong artist", 200, `{"album":{"artist":"Air Supply","name":"Blue","image":[{"#text":"https://cdn.test/cover.jpg"}]}}`, Result{State: Miss}},
		{"malformed album", 200, `{"album":{"name":"Blue"}}`, Result{State: Temporary}},
		{"ambiguous error", 200, `{"error":6,"message":"Album not found"}`, Result{State: Temporary}},
		{"invalid api key", 200, `{"error":10}`, Result{State: Temporary, playLocal: true}},
		{"suspended api key", 403, `{"error":26}`, Result{State: Temporary, playLocal: true}},
		{"api throttle", 200, `{"error":29}`, Result{State: Temporary, WaitMs: 45_000}},
		{"http throttle", 429, ``, Result{State: Temporary, WaitMs: 45_000}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := PrepareCatalog("lastfm", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{LastFMKey: "synthetic"})
			got := req.Resolve(func(string, string) (Reply, error) {
				headers := map[string]string{}
				if tt.want.WaitMs != 0 {
					headers["retry-after"] = "45"
				}
				return Reply{Status: tt.status, Body: []byte(tt.body), Headers: headers}, nil
			}).Result()
			if got != tt.want {
				t.Fatalf("last.fm outcome: %+v", got)
			}
		})
	}
	got := PrepareCatalog("lastfm", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{}).Resolve(func(string, string) (Reply, error) {
		t.Fatal("last.fm sent a request without a key")
		return Reply{}, nil
	}).Result()
	if got.State != Unavailable {
		t.Fatalf("last.fm without key: %+v", got)
	}
}

func TestNative_RequiresPermissionAndEvidence(t *testing.T) {
	track := Meta{TrackID: "native-track", AlbumID: "release-mbid"}
	const ref = "https://music.test/cover?sig=synthetic"
	calls := 0
	evidence := NativeReference{URL: ref}
	p := Native{Sign: func(id string) (NativeReference, error) {
		calls++
		if id != "native-track" {
			t.Fatalf("signed wrong ID: %q", id)
		}
		return evidence, nil
	}}
	if got := p.Resolve(track); got.State != Unavailable || calls != 0 {
		t.Fatalf("native picked with no permission: %d, %+v", calls, got)
	}
	p.Allowed = true
	if got := p.Resolve(track); got != (Result{State: Temporary}) {
		t.Fatalf("signer success passed as evidence: %+v", got)
	}
	evidence.Cover = CoverPresent
	if got := p.Resolve(track); got != (Result{State: Temporary}) {
		t.Fatalf("unqualified delivery passed as evidence: %+v", got)
	}
	evidence.Reachable = true
	if got := p.Resolve(track); got != (Result{State: Hit, URL: ref}) {
		t.Fatalf("qualified native reference: %+v", got)
	}
	evidence.Cover = CoverAbsent
	if got := p.Resolve(track); got != (Result{State: Miss}) {
		t.Fatalf("no-cover reply: %+v", got)
	}
}

func TestCatalog_DropsTransportDetails(t *testing.T) {
	got := PrepareCatalog("itunes", Meta{Artist: "Air", Album: "Blue"}, CatalogInputs{}).Resolve(func(string, string) (Reply, error) {
		return Reply{}, errors.New("synthetic request data")
	}).Result()
	if got != (Result{State: Temporary}) {
		t.Fatalf("transport outcome: %+v", got)
	}
}
