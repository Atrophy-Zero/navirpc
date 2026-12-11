//go:build wasip1

package main

import (
	"encoding/json"
	"errors"
	"fmt"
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
)

const centralClientID = "1522831068774924308"

// clear the card as soon as playback stops, there's no timer to fire a deferred clear.
const clearDebounceMs = 0

// keepalive and flush tick, well under the 20-min session TTL, frequent enough to
// resync a throttled scrub within the rate window.
const tickCron = "@every 15s"

type plugin struct{}

func init() {
	lifecycle.Register(&plugin{})
	scrobbler.Register(&plugin{})
	scheduler.Register(&plugin{})
}

var (
	_ lifecycle.InitProvider     = (*plugin)(nil)
	_ scheduler.CallbackProvider = (*plugin)(nil)
)

func readBindings() auth.Bindings {
	raw, _ := pdk.GetConfig("users")
	return auth.ParseBindings(raw, centralClientID)
}

func (plugin) OnInit() error {
	now := time.Now()
	store := kvStore{}
	bindings := readBindings()
	for user := range bindings.Members {
		if _, ok := bindings.Active[user]; !ok {
			pdk.Log(pdk.LogWarn, "navirpc: invalid or duplicate binding for "+user)
		}
	}
	for user, binding := range bindings.Active {
		if err := auth.Adopt(store, user, binding.Seed, binding.ClientID); err != nil {
			warnUser(user, "adopt binding", err)
			continue
		}
		st, found, err := loadSnapshot(user)
		if err != nil {
			warnUser(user, "read playback", err)
			continue
		}
		if !found {
			continue
		}
		ps, _, err := loadPresence(user)
		if err != nil {
			warnUser(user, "read presence", err)
			continue
		}
		if snap, armed := presence.ArmClear(clearDebounceMs, st.Snapshot, ps.PublishedSeq, now.UnixMilli()); armed {
			st.Snapshot = snap
			if err := saveSnapshot(user, st); err != nil {
				warnUser(user, "save startup clear", err)
			}
		}
	}
	if bindings.Complete {
		retireAbsent(bindings.Members)
	} else {
		pdk.Log(pdk.LogWarn, "navirpc: incomplete users config, skipping retirement")
	}
	if _, err := host.SchedulerScheduleRecurring(tickCron, "", "keepalive"); err != nil {
		pdk.Log(pdk.LogWarn, "navirpc: scheduler register failed: "+err.Error())
	}
	return nil
}

func retireAbsent(configured map[string]bool) {
	absent := map[string]bool{}
	for _, prefix := range []string{"token:", "playback:", "presence:"} {
		keys, err := host.KVStoreList(prefix)
		if err != nil {
			pdk.Log(pdk.LogWarn, "navirpc: list "+prefix+" for retirement: "+err.Error())
			return
		}
		for _, key := range keys {
			if user, ok := strings.CutPrefix(key, prefix); ok && !configured[user] {
				absent[user] = true
			}
		}
	}
	for user := range absent {
		if err := retireUser(user); err != nil {
			warnUser(user, "retire binding", err)
		}
	}
}

func retireUser(user string) error {
	s, hasToken, err := (kvStore{}).Load(user)
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	_, hasPlayback, err := loadSnapshot(user)
	if err != nil {
		return fmt.Errorf("read playback: %w", err)
	}
	ps, hasPresence, err := loadPresence(user)
	if err != nil {
		return fmt.Errorf("read presence: %w", err)
	}
	if ps.SessionToken != "" {
		if !auth.UsableBearer(s, time.Now().Unix()) {
			return errors.New("clear needs a usable bearer")
		}
		creds := presence.Creds{Access: s.Access, ClientID: s.ClientID}
		if err := (discord.Publisher{D: hostDoer{}}).Clear(user, ps.SessionToken, creds); err != nil {
			return fmt.Errorf("clear card: %w", err)
		}
	}
	// delete the token first and a failed kv delete leaves the local handle without its credential
	for _, record := range []struct {
		prefix string
		found  bool
	}{{"playback", hasPlayback}, {"presence", hasPresence}, {"token", hasToken}} {
		if record.found {
			if err := host.KVStoreDelete(record.prefix + ":" + user); err != nil {
				return fmt.Errorf("delete %s: %w", record.prefix, err)
			}
		}
	}
	return nil
}

func (plugin) PlaybackReport(r scrobbler.PlaybackReportRequest) error {
	nowMs := time.Now().UnixMilli()
	// bail before touching the store, a trailing stop from someone just pulled out of the
	// config would otherwise recreate the keys the sweep just took, and the sweep only runs
	// on init so theyd sit there till the next restart. miserable thing to track down
	binding, ok := readBindings().Active[r.Username]
	if !ok {
		return nil
	}
	st, _, err := loadSnapshot(r.Username)
	if err != nil {
		warnUser(r.Username, "read playback", err)
		return nil
	}
	if _, _, err := loadPresence(r.Username); err != nil {
		warnUser(r.Username, "read presence", err)
		return nil
	}
	us := presence.RestoreUserState(clearDebounceMs, st.Snapshot)

	var desired presence.Desired
	switch r.State {
	case "playing", "starting":
		l := parseLook(r.Username, binding.Config)
		tk := track(r)
		act := presence.Map(tk, l.Prefs(), r.PositionMs, nowMs)
		// resolve art only on an album change, keyed off the raw track identity. the
		// rendered state text is a user template and can be anything
		m := art.Meta{RGID: tk.RGID, AlbumID: tk.AlbumID, Artist: tk.Artist, Album: tk.Album}
		if key := art.Key(m); key != "" && key == st.ArtKey {
			act.LargeImage = st.ArtURL
		} else {
			act.LargeImage, _ = art.Chain(art.Build(configuredArtProviders()), m, httpGetter{})
			st.ArtKey, st.ArtURL = key, act.LargeImage
		}
		desired, _ = us.OnReport(r.State, act, nowMs)
	case "paused", "stopped", "expired":
		us.OnReport(r.State, presence.Activity{}, nowMs)
		desired, _ = us.Due(nowMs)
	default:
		return nil
	}
	st.Snapshot = us.Snapshot()
	if err := saveSnapshot(r.Username, st); err != nil {
		warnUser(r.Username, "save playback", err)
		return nil
	}

	if desired.Seq == 0 {
		return nil
	}
	store := boundTokenStore{binding: binding}
	s, err := auth.EnsureFresh(r.Username, store, discord.Refresher{D: hostDoer{}}, time.Now().Unix())
	if err != nil {
		if errors.Is(err, auth.ErrInvalidGrant) {
			pdk.Log(pdk.LogError, "navirpc: reconnect required for "+r.Username+": "+err.Error())
		} else {
			warnUser(r.Username, "renew token", err)
		}
		return nil
	}
	if !binding.Matches(s) {
		return nil
	}
	// the tick may have cleared the handle while we were waiting on http
	ps, _, err := loadPresence(r.Username)
	if err != nil {
		warnUser(r.Username, "read presence before publish", err)
		return nil
	}
	creds := presence.Creds{Access: s.Access, ClientID: s.ClientID}
	ps, err = presence.Reconcile(r.Username, desired, ps, discord.Publisher{D: hostDoer{}}, creds, nowMs)
	if err != nil {
		warnUser(r.Username, "reconcile", err)
	}
	if err := savePresence(r.Username, ps); err != nil {
		warnUser(r.Username, "save presence result", err)
	}
	return nil
}

// the scheduler tick, keepalive and flush per active user, using the stored access
// token. it never refreshes so the token key stays single-owner, and it writes only
// the presence key.
func (plugin) OnCallback(scheduler.SchedulerCallbackRequest) error {
	now := time.Now()
	for user, binding := range readBindings().Active {
		snap, _, err := loadSnapshot(user)
		if err != nil {
			warnUser(user, "read playback", err)
			continue
		}
		if snap.LastKind == "" {
			continue // nothing active to keep alive
		}
		s, ok, err := (kvStore{}).Load(user)
		if err != nil {
			warnUser(user, "read token", err)
			continue
		}
		if !ok || !binding.Matches(s) || !auth.UsableBearer(s, now.Unix()) || auth.NeedsRefresh(s, now.Unix()) {
			continue // no usable access token, the report path refreshes on the next action
		}
		ps, _, err := loadPresence(user)
		if err != nil {
			warnUser(user, "read presence", err)
			continue
		}
		if ps.SessionToken == "" {
			continue // no session, nothing to keep alive or clear, only the report path creates one
		}
		desired := presence.Desired{Seq: snap.Seq, Kind: snap.LastKind, Act: snap.LastAct}
		creds := presence.Creds{Access: s.Access, ClientID: s.ClientID}
		ps, err = presence.Reconcile(user, desired, ps, discord.Publisher{D: hostDoer{}}, creds, now.UnixMilli())
		if err != nil {
			warnUser(user, "tick", err)
		}
		if err := savePresence(user, ps); err != nil {
			warnUser(user, "save presence result", err)
		}
	}
	return nil
}

func track(r scrobbler.PlaybackReportRequest) presence.Track {
	return presence.Track{
		Title: r.Track.Title, Artist: r.Track.Artist, AlbumArtist: r.Track.AlbumArtist, Album: r.Track.Album,
		RGID: r.Track.MBZReleaseGroupID, AlbumID: r.Track.MBZAlbumID,
		DurationMs: int64(r.Track.Duration * 1000),
	}
}

// the per-user look, authored on the connect page and pasted into the config field. an
// empty field or an absent key falls back to the default card.
func parseLook(username, config string) presence.Look {
	var l presence.Look
	if config == "" {
		return l
	}
	if json.Unmarshal([]byte(config), &l) != nil {
		pdk.Log(pdk.LogWarn, "navirpc: look config for "+username+" is not valid json, using the default card")
	}
	return l
}

// an absent or blank setting defaults to caa then itunes, an explicit empty list is no art.
func configuredArtProviders() []art.ProviderConfig {
	raw, ok := pdk.GetConfig("art_providers")
	if !ok || raw == "" {
		return art.DefaultProviders
	}
	var names []string
	if json.Unmarshal([]byte(raw), &names) != nil {
		return art.DefaultProviders
	}
	cfgs := make([]art.ProviderConfig, 0, len(names))
	for _, n := range names {
		cfgs = append(cfgs, art.ProviderConfig{Name: n})
	}
	return cfgs
}

func (plugin) IsAuthorized(r scrobbler.IsAuthorizedRequest) (bool, error) {
	binding, ok := readBindings().Active[r.Username]
	if !ok {
		return false, nil
	}
	s, ok, err := (kvStore{}).Load(r.Username)
	if err != nil {
		return false, err
	}
	return ok && binding.Matches(s) && !s.Dead, nil
}

func warnUser(user, op string, err error) {
	pdk.Log(pdk.LogWarn, "navirpc: "+op+" for "+user+": "+err.Error())
}

func (plugin) NowPlaying(scrobbler.NowPlayingRequest) error { return nil }
func (plugin) Scrobble(scrobbler.ScrobbleRequest) error     { return nil }

func main() {}
