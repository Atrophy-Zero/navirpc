//go:build wasip1

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"atrophy/navirpc/internal/art"
	"atrophy/navirpc/internal/auth"
	"atrophy/navirpc/internal/discord"
	"atrophy/navirpc/internal/presence"
	"github.com/navidrome/navidrome/plugins/pdk/go/host"
	"github.com/navidrome/navidrome/plugins/pdk/go/lifecycle"
	"github.com/navidrome/navidrome/plugins/pdk/go/pdk"
	"github.com/navidrome/navidrome/plugins/pdk/go/scheduler"
	"github.com/navidrome/navidrome/plugins/pdk/go/scrobbler"
	"github.com/navidrome/navidrome/plugins/pdk/go/taskworker"
)

const (
	centralClientID = "1522831068774924308"
	fallbackImage   = "https://raw.githubusercontent.com/navidrome/navidrome/v0.65.0/resources/logo-192x192.png"
)

type plugin struct{}

func init() {
	lifecycle.Register(&plugin{})
	scrobbler.Register(&plugin{})
	scheduler.Register(&plugin{})
	taskworker.Register(&plugin{})
}

var (
	_ lifecycle.InitProvider         = (*plugin)(nil)
	_ scheduler.CallbackProvider     = (*plugin)(nil)
	_ taskworker.TaskExecuteProvider = (*plugin)(nil)
)

func runtime() presence.Runtime {
	return presence.Runtime{
		KV: kvStore{}, Now: time.Now,
		ReadBindings: readBindings, HasGrant: hasGrant,
		Refresh: discord.Refresher{D: hostDoer{}}, Publisher: discord.Publisher{D: hostDoer{}},
		Artwork: func() presence.ArtSettings {
			settings, _ := readArtSettings()
			return settings
		},
		ArtFetch: fetchArt,
		Schedule: schedule, ScheduleOnce: scheduleOnce, CancelSchedule: cancelSchedule,
		CreateQueue: createQueue, Enqueue: enqueue, TaskStatus: taskStatus,
		ScanTiming: func(setup, visits time.Duration) {
			pdk.Log(pdk.LogDebug, fmt.Sprintf("navirpc: scan setup %s, visits %s", setup, visits))
		},
	}
}

func readArtSettings() (presence.ArtSettings, error) {
	policy, err := readArtPolicy()
	storefront, _ := host.ConfigGet("itunes_storefront")
	lastFMKey, _ := host.ConfigGet("lastfm_api_key")
	audioDBKey, _ := host.ConfigGet("audio_db_api_key")
	findUntagged, _ := host.ConfigGet("caa_find_untagged")
	native := art.NavidromeArt{Call: host.SubsonicAPICall, TrackURL: host.ArtworkGetTrackUrl, AlbumURL: host.ArtworkGetAlbumUrl}
	return presence.ArtSettings{
		Policy: policy, Fallback: fallbackImage,
		Catalog: art.CatalogInputs{
			ITunesStorefront: storefront, LastFMKey: strings.TrimSpace(lastFMKey),
			AudioDBKey: audioDBKey, CAAFindUntagged: findUntagged == "true",
		},
		ReadNative: native.Read, NativeRevision: "resolved-cover",
	}, err
}

func readArtPolicy() (presence.ArtPolicy, error) {
	raw, present := host.ConfigGet("art_providers")
	names, err := art.ParseProviders(raw, present, []string{"coverartarchive", "itunes"})
	if err != nil {
		return presence.ArtPolicy{}, err
	}
	for _, name := range names {
		switch name {
		case "coverartarchive", "itunes", "lastfm", art.AudioDBProvider, art.NativeProvider:
		default:
			return presence.ArtPolicy{}, errors.New("unsupported artwork provider")
		}
	}
	return presence.ArtPolicy{Providers: names, SharePublic: true, AllowNative: slices.Contains(names, art.NativeProvider)}, nil
}

func configuredBindings() auth.Bindings {
	raw, present := host.ConfigGet("users")
	if !present {
		raw = "[]"
	}
	return auth.ParseBindings(raw, centralClientID)
}

func readBindings() (auth.Bindings, error) {
	b := configuredBindings()
	if !b.Complete && len(b.Members) == 0 {
		return b, errors.New("unreadable users config")
	}
	return b, nil
}

func hasGrant(user string) (bool, error) {
	granted, err := host.UsersGetUsers()
	if err != nil {
		return false, errors.New("read host user grant failed")
	}
	return slices.ContainsFunc(granted, func(g host.User) bool { return g.UserName == user }), nil
}

func (plugin) OnInit() error {
	err := runtime().Start()
	settings, artErr := readArtSettings()
	if _, ok := art.NormalizeITunesStorefront(settings.Catalog.ITunesStorefront); artErr != nil {
		pdk.Log(pdk.LogWarn, "navirpc: invalid artwork provider config, skipping cover lookups")
	} else if !ok && slices.Contains(settings.Policy.Providers, "itunes") {
		pdk.Log(pdk.LogWarn, "navirpc: invalid itunes storefront, skipping itunes")
	}
	b := configuredBindings()
	if !b.Complete {
		pdk.Log(pdk.LogWarn, "navirpc: incomplete users config, absence won't retire a binding")
	}
	for user := range b.Members {
		binding, ok := b.Active[user]
		if !ok {
			pdk.Log(pdk.LogWarn, fmt.Sprintf("navirpc: invalid or duplicate binding for %q", user))
		} else if _, valid := presence.ParseLook(binding.Config); !valid && strings.TrimSpace(binding.Config) != "" {
			pdk.Log(pdk.LogWarn, fmt.Sprintf("navirpc: invalid look config for %q, using last good look or defaults", user))
		}
	}
	return err
}

func (plugin) IsAuthorized(r scrobbler.IsAuthorizedRequest) (bool, error) {
	return runtime().Authorized(r.Username)
}

func (plugin) PlaybackReport(r scrobbler.PlaybackReportRequest) error {
	t := r.Track
	err := runtime().PlaybackReport(r.Username, r.Timestamp, presence.Report{
		Player: r.PlayerId, TrackID: t.ID, State: r.State, PositionMs: r.PositionMs, Rate: r.PlaybackRate,
		Track: presence.Track{
			Title: t.Title, Artist: t.Artist, AlbumArtist: t.AlbumArtist, Album: t.Album,
			RGID: t.MBZReleaseGroupID, AlbumID: t.MBZAlbumID, DurationMs: int64(float64(t.Duration) * 1000),
		},
	})
	if err != nil {
		// the scrobbler adapter bins the error text before its report worker logs it
		pdk.Log(pdk.LogWarn, fmt.Sprintf("navirpc: report for %q: %v", r.Username, err))
	}
	return err
}

func (plugin) NowPlaying(scrobbler.NowPlayingRequest) error { return nil }
func (plugin) Scrobble(scrobbler.ScrobbleRequest) error     { return nil }

func main() {}
