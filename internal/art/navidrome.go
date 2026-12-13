package art

import (
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"atrophy/navirpc/internal/cardurl"
)

const nativeCoverSize = 300

var (
	nativeContentHash = regexp.MustCompile(`^[0-9a-f]{16}$`)
	nativeImagePath   = regexp.MustCompile(`/share/img/[A-Za-z0-9_-]+[.][A-Za-z0-9_-]+[.][A-Za-z0-9_-]+$`)
)

type NavidromeArt struct {
	Call     func(uri string) (string, error)
	TrackURL func(id string, size int32) (string, error)
	AlbumURL func(id string, size int32) (string, error)
}

type nativeItem struct {
	ID       string `json:"id"`
	AlbumID  string `json:"albumId"`
	CoverArt string `json:"coverArt"`
}

func (n NavidromeArt) Read(user, trackID string) (NativeReference, error) {
	song, err := n.item(user, "getSong", trackID)
	if err != nil {
		return NativeReference{}, err
	}
	// in some cases navidrome hands out bare ids before it has looked for the cover
	if resolvedNativeCover(song.CoverArt, "mf", trackID) {
		return signedNative(n.TrackURL, trackID)
	}
	if song.AlbumID != "" {
		if resolvedNativeCover(song.CoverArt, "al", song.AlbumID) {
			return signedNative(n.AlbumURL, song.AlbumID)
		}
		album, err := n.item(user, "getAlbum", song.AlbumID)
		if err != nil {
			return NativeReference{}, err
		}
		if resolvedNativeCover(album.CoverArt, "al", song.AlbumID) {
			return signedNative(n.AlbumURL, song.AlbumID)
		}
		if song.CoverArt == "" && album.CoverArt == "" {
			return NativeReference{Cover: CoverAbsent}, nil
		}
	}
	return NativeReference{Cover: CoverUnknown}, nil
}

func resolvedNativeCover(cover, kind, id string) bool {
	hash, ok := strings.CutPrefix(cover, kind+"-"+id+"_")
	return ok && nativeContentHash.MatchString(hash)
}

func (n NavidromeArt) item(user, method, id string) (nativeItem, error) {
	query := url.Values{"u": {user}, "id": {id}}
	body, err := n.Call("/" + method + "?" + query.Encode())
	if err != nil {
		return nativeItem{}, errors.New("read navidrome artwork metadata")
	}
	var envelope struct {
		Response struct {
			Status string     `json:"status"`
			Song   nativeItem `json:"song"`
			Album  nativeItem `json:"album"`
		} `json:"subsonic-response"`
	}
	if json.Unmarshal([]byte(body), &envelope) != nil || envelope.Response.Status != "ok" {
		return nativeItem{}, errors.New("invalid navidrome artwork metadata")
	}
	item := envelope.Response.Song
	if method == "getAlbum" {
		item = envelope.Response.Album
	}
	if item.ID != id {
		return nativeItem{}, errors.New("navidrome artwork item mismatch")
	}
	return item, nil
}

func signedNative(sign func(string, int32) (string, error), id string) (NativeReference, error) {
	raw, err := sign(id, nativeCoverSize)
	if err != nil {
		return NativeReference{}, errors.New("sign navidrome artwork")
	}
	u, ok := cardurl.ParseWeb(raw)
	if !ok || u.Scheme != "https" || strings.Contains(raw, "#") || u.RawQuery != "size="+strconv.Itoa(nativeCoverSize) ||
		!nativeImagePath.MatchString(u.EscapedPath()) {
		return NativeReference{Cover: CoverUnknown}, nil
	}
	name := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(name); err == nil {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
			return NativeReference{Cover: CoverUnknown}, nil
		}
	} else if !strings.Contains(name, ".") || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".local") {
		return NativeReference{Cover: CoverUnknown}, nil
	}
	return NativeReference{Cover: CoverPresent, URL: raw}, nil
}
