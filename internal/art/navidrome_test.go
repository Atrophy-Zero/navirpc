package art

import (
	"net/url"
	"slices"
	"testing"
)

func TestNavidromeArt_SelectsResolvedCover(t *testing.T) {
	const signed = "https://music.example.test/navidrome/share/img/header.payload.signature?size=300"
	for _, tc := range []struct {
		name, songCover, albumCover string
		want                        NativeCover
		calls                       []string
	}{
		{"track", "mf-track_d34db33f00000001", "", CoverPresent, []string{"song", "sign track"}},
		{"inherited album", "al-album_d34db33f00000002", "", CoverPresent, []string{"song", "sign album"}},
		{"album", "dc-album:1", "al-album_d34db33f00000002", CoverPresent, []string{"song", "album", "sign album"}},
		{"unresolved", "dc-album:1", "al-album", CoverUnknown, []string{"song", "album"}},
		{"unrelated ids", "mf-other_d34db33f00000001", "al-other_d34db33f00000002", CoverUnknown, []string{"song", "album"}},
		{"absent", "", "", CoverAbsent, []string{"song", "album"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			n := NavidromeArt{
				Call: func(raw string) (string, error) {
					u, err := url.Parse(raw)
					if err != nil || u.Query().Get("u") != "a&b" {
						t.Fatalf("metadata request: %q", raw)
					}
					switch {
					case u.Path == "/getSong" && u.Query().Get("id") == "track":
						calls = append(calls, "song")
						return `{"subsonic-response":{"status":"ok","song":{"id":"track","albumId":"album","coverArt":"` + tc.songCover + `"}}}`, nil
					case u.Path == "/getAlbum" && u.Query().Get("id") == "album":
						calls = append(calls, "album")
						return `{"subsonic-response":{"status":"ok","album":{"id":"album","coverArt":"` + tc.albumCover + `"}}}`, nil
					default:
						t.Fatalf("metadata request: %q", raw)
						return "", nil
					}
				},
				TrackURL: func(id string, size int32) (string, error) {
					if id != "track" || size != 300 {
						t.Fatalf("sign track: id=%q size=%d", id, size)
					}
					calls = append(calls, "sign track")
					return signed, nil
				},
				AlbumURL: func(id string, size int32) (string, error) {
					if id != "album" || size != 300 {
						t.Fatalf("sign album: id=%q size=%d", id, size)
					}
					calls = append(calls, "sign album")
					return signed, nil
				},
			}
			got, err := n.Read("a&b", "track")
			want := NativeReference{Cover: tc.want}
			if tc.want == CoverPresent {
				want.URL = signed
			}
			if err != nil || got != want || !slices.Equal(calls, tc.calls) {
				t.Fatalf("cover=%+v calls=%v err=%v", got, calls, err)
			}
		})
	}
}

func TestNavidromeArt_DoesNotSignMismatchedItem(t *testing.T) {
	n := NavidromeArt{Call: func(string) (string, error) {
		return `{"subsonic-response":{"status":"ok","song":{"id":"other","coverArt":"mf-other_d34db33f00000001"}}}`, nil
	}}
	if got, err := n.Read("listener", "track"); err == nil || got != (NativeReference{}) {
		t.Fatalf("metadata mismatch: %+v err=%v", got, err)
	}
}

func TestSignedNative_SkipsUnusableURL(t *testing.T) {
	for _, raw := range []string{
		"http://music.example.test/share/img/header.payload.signature?size=300",
		"https://127.0.0.1/share/img/header.payload.signature?size=300",
		"https://music.example.test/rest/getCoverArt.view?size=300",
	} {
		got, err := signedNative(func(string, int32) (string, error) { return raw, nil }, "track")
		if err != nil || got != (NativeReference{Cover: CoverUnknown}) {
			t.Fatalf("unusable reference: %+v err=%v", got, err)
		}
	}
}
