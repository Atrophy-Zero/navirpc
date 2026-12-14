package presence

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"atrophy/navirpc/internal/art"
	"atrophy/navirpc/internal/cardurl"
)

const (
	artPrefix  = "v3:art:"
	catalogKey = "v3:art-catalog"
)

type ArtPolicy struct {
	Providers   []string
	SharePublic bool
	AllowNative bool
}

type ArtSettings struct {
	Policy         ArtPolicy
	Fallback       string
	Catalog        art.CatalogInputs
	ReadNative     func(user, trackID string) (art.NativeReference, error)
	NativeRevision string
}

type artConfig struct {
	ArtSettings
	policyID string
	native   art.Native
}

func (r Runtime) artConfig() artConfig {
	if r.Artwork == nil {
		return artConfig{}
	}
	c := artConfig{ArtSettings: r.Artwork()}
	c.Policy.Providers, _ = art.ParseProviders("", false, c.Policy.Providers)
	if u, ok := cardurl.ParseWeb(c.Fallback); !ok || u.Scheme != "https" {
		c.Fallback = ""
	}
	c.native = art.Native{
		Allowed: c.Policy.AllowNative && c.NativeRevision != "" && c.ReadNative != nil,
		Read:    c.ReadNative,
	}
	if len(c.Policy.Providers) == 0 {
		return c
	}
	key := strconv.AppendBool(nil, c.Policy.SharePublic)
	for _, name := range c.Policy.Providers {
		key = strconv.AppendQuote(key, name)
	}
	key = append(key, 0)
	if slices.Contains(c.Policy.Providers, "lastfm") {
		key = strconv.AppendQuote(key, c.Catalog.LastFMKey)
	}
	key = append(key, 0)
	if slices.Contains(c.Policy.Providers, art.NativeProvider) && c.native.Allowed {
		key = strconv.AppendQuote(key, c.NativeRevision)
	}
	if slices.Contains(c.Policy.Providers, "itunes") {
		if country, ok := art.NormalizeITunesStorefront(c.Catalog.ITunesStorefront); !ok {
			key = append(key, 0, '!')
		} else if country != "" {
			key = strconv.AppendQuote(append(key, 0), country)
		}
	}
	if slices.Contains(c.Policy.Providers, art.AudioDBProvider) {
		value, ok := art.AudioDBKey(c.Catalog.AudioDBKey)
		if !ok {
			value = "!"
		}
		key = strconv.AppendQuote(append(key, 0, 'a', 'd', 'b', '='), value)
	}
	if c.Catalog.CAAFindUntagged && slices.Contains(c.Policy.Providers, "coverartarchive") {
		key = append(key, 0, 'c', 'a', 'a', '+')
	}
	hash := sha256.Sum256(key)
	c.policyID = hex.EncodeToString(hash[:])
	return c
}

type artStamp struct {
	Epoch, Player, TrackID, Policy string
	Revision, PlaySeq              uint64
}

type artMemo struct {
	For       artStamp
	UntilMs   int64
	Evidence  map[string]art.CatalogEvidence
	Discovery art.CatalogEvidence `json:",omitzero"`
}

type artPlay struct {
	stamp    artStamp
	meta     art.Meta
	until    int64
	lastCard *Activity
}

func (p artPlay) hasCoverChange(plan art.CatalogPlan) bool {
	return plan.ImageIndex >= 0 && (p.lastCard == nil || p.lastCard.LargeImage != plan.Image)
}

func (c artConfig) play(i Intent, epoch string, rev uint64, now int64) artPlay {
	if c.policyID == "" || i.Epoch != epoch || i.PlaySeq == 0 || !i.Playing || i.Report.AtMs > now {
		return artPlay{}
	}
	_, _, until, ok := playClock(i.Report)
	if !ok || until <= now {
		return artPlay{}
	}
	t := i.Report.Track
	return artPlay{
		stamp: artStamp{Epoch: epoch, Player: i.Report.Player, TrackID: i.Report.TrackID, Policy: c.policyID, Revision: rev, PlaySeq: i.PlaySeq},
		meta:  art.Meta{TrackID: i.Report.TrackID, RGID: t.RGID, AlbumID: t.AlbumID, Artist: t.Artist, AlbumArtist: t.AlbumArtist, Album: t.Album},
		until: until,
	}
}

func (c artConfig) shares(name string) bool {
	return name != art.NativeProvider && c.Policy.SharePublic && slices.Contains(c.Policy.Providers, name)
}

func (c artConfig) slots(p artPlay, m artMemo, catalog bool) []art.CatalogSlot {
	slots := make([]art.CatalogSlot, len(c.Policy.Providers))
	for i, name := range c.Policy.Providers {
		slots[i] = c.slot(name, p.meta, m, catalog)
	}
	return slots
}

func (c artConfig) slot(name string, meta art.Meta, memo artMemo, catalog bool) art.CatalogSlot {
	current := memo.Evidence[name]
	switch {
	case name == art.NativeProvider:
		return c.native.Slot(meta, current)
	case catalog:
		slot := art.CatalogSlot{Request: art.PrepareCatalog(name, meta, c.Catalog), Current: current, Share: c.shares(name)}
		if name == "coverartarchive" {
			slot.Discovery, slot.DiscoveryCurrent = art.PrepareCAADiscovery(meta, c.Catalog), memo.Discovery
		}
		return slot
	default:
		return art.CatalogSlot{}
	}
}

func (m artMemo) forPlay(p artPlay, now int64) artMemo {
	if m.For != p.stamp || now >= m.UntilMs {
		return artMemo{For: p.stamp}
	}
	return m
}

type artGuard struct{ policy, fallback string }

func (c artConfig) guard() artGuard { return artGuard{c.policyID, c.Fallback} }

type artSelection struct {
	image   string
	guard   artGuard
	untilMs int64
}

func (r Runtime) selectArt(user, epoch string, i Intent, rev uint64) (artSelection, error) {
	c := r.artConfig()
	selected := artSelection{image: c.Fallback, guard: c.guard()}
	p := c.play(i, epoch, rev, r.Now().UnixMilli())
	if p.stamp.PlaySeq == 0 {
		return selected, nil
	}
	_, memo, plan, err := r.planArt(user, c, p)
	if err == nil {
		selected.image, selected.untilMs = plan.Image, plan.ImageUntilMs
		if plan.ImageLocal {
			selected.untilMs = min(selected.untilMs, memo.UntilMs)
		}
	}
	return selected, err
}

func (r Runtime) planArt(user string, c artConfig, p artPlay) (art.CatalogCache, artMemo, art.CatalogPlan, error) {
	s := runtimeStore{r.KV}
	cache, err := s.catalog()
	if err != nil {
		return cache, artMemo{}, art.CatalogPlan{}, err
	}
	var memo artMemo
	if p.stamp.Revision != 0 {
		memo, err = s.art(user)
		if err != nil {
			return cache, artMemo{}, art.CatalogPlan{}, err
		}
	}
	now := r.Now().UnixMilli()
	memo = memo.forPlay(p, now)
	return cache, memo, cache.Plan(c.slots(p, memo, r.ArtFetch != nil), now, c.Fallback), nil
}

func (r Runtime) liveArt(user, epoch string) (artConfig, artPlay, error) {
	if ok, err := r.ready(epoch); err != nil || !ok {
		return artConfig{}, artPlay{}, err
	}
	o := r.owner(epoch)
	rec, _, err := o.Store.LoadOwner(user)
	if err != nil || rec.Active == nil || rec.Active.Login.Dead {
		return artConfig{}, artPlay{}, err
	}
	in := o.inputs(user)
	if in.err != nil || !rec.allowsPlay(rec.Active, in) {
		return artConfig{}, artPlay{}, in.err
	}
	c := r.artConfig()
	p := c.play(in.intent, epoch, rec.Active.Revision, r.Now().UnixMilli())
	// an active update can replace that image before the publisher runs again
	if rec.Active.Pending != update || rec.Active.HoldReported {
		p.lastCard = rec.Active.LastCard
	}
	return c, p, nil
}

func (r Runtime) runArt(user, epoch string) error {
	c, play, err := r.liveArt(user, epoch)
	if err != nil || play.stamp.PlaySeq == 0 {
		return err
	}
	cache, memo, before, err := r.planArt(user, c, play)
	if err != nil || (before.LookupIndex < 0 && !play.hasCoverChange(before)) {
		return err
	}
	// KV read can stall too, check the play again before sending anything
	c, live, err := r.liveArt(user, epoch)
	if err != nil || live.stamp != play.stamp {
		return err
	}
	now := r.Now().UnixMilli()
	if now >= live.until {
		return nil
	}
	memo = memo.forPlay(live, now)
	slots := c.slots(live, memo, r.ArtFetch != nil)
	before = cache.Plan(slots, now, c.Fallback)
	if before.LookupIndex < 0 {
		if live.hasCoverChange(before) {
			return r.wakeUser(epoch, user, "v2:w:a:")
		}
		return nil
	}
	name := c.Policy.Providers[before.LookupIndex]
	slot := cache.EffectiveSlot(slots[before.LookupIndex], now)
	// a mb hit makes caa next, keep the old inputs to check the search we sent
	guardCache, guardMemo := cache, memo
	observed, shared, err := r.resolveArt(user, c, live, name, slot, guardMemo, &cache)
	if err != nil {
		return err
	}
	// the listener memo and wake can't survive a skip
	c, live, err = r.liveArtRequest(user, play.stamp, name, slot.Key(), guardCache, guardMemo)
	if err != nil {
		return err
	}
	if live.stamp.PlaySeq == 0 {
		// pacing can keep the next report from queuing the art turn it would normally get
		if slot.Request.Paced() && shared && observed.State == art.Hit && observed.URL != "" {
			return r.wakeSharedCover(user, play.stamp, observed.URL)
		}
		return nil
	}
	now = r.Now().UnixMilli()
	if now >= live.until {
		return nil
	}
	memo = memo.forPlay(live, now)
	if !shared && observed.Key != "" {
		if memo.Evidence == nil {
			memo.Evidence = make(map[string]art.CatalogEvidence)
		}
		if slot.IsDiscovery() {
			memo.Discovery = observed
		} else {
			memo.Evidence[name] = observed
		}
		memo.UntilMs = live.until
		ttl := (live.until-now-1)/1000 + 1
		if err := (runtimeStore{r.KV}).saveArt(user, memo, ttl); err != nil {
			return fmt.Errorf("save listener artwork: %w", err)
		}
		c, live, err = r.liveArtRequest(user, play.stamp, name, slot.Key(), guardCache, guardMemo)
		if err != nil || live.stamp.PlaySeq == 0 {
			return err
		}
		now = r.Now().UnixMilli()
	}
	if now >= live.until {
		return nil
	}
	memo = memo.forPlay(live, now)
	after := cache.Plan(c.slots(live, memo, r.ArtFetch != nil), now, c.Fallback)
	var wakeErr error
	if before.Image != after.Image || live.hasCoverChange(after) {
		wakeErr = r.wakeUser(epoch, user, "v2:w:a:")
	}
	if after.LookupIndex >= 0 {
		return errors.Join(wakeErr, r.wake(epoch, "v3:w:art:"+user, artQueue, user))
	}
	return wakeErr
}

func (r Runtime) wakeSharedCover(user string, prior artStamp, image string) error {
	c, play, err := r.liveArt(user, prior.Epoch)
	if err != nil || play.stamp.PlaySeq == 0 || play.stamp == prior ||
		play.stamp.Revision != prior.Revision || play.stamp.Policy != prior.Policy {
		return err
	}
	_, _, plan, err := r.planArt(user, c, play)
	if err != nil || plan.Image != image || !play.hasCoverChange(plan) {
		return err
	}
	return r.wakeUser(prior.Epoch, user, "v2:w:a:")
}

func (r Runtime) liveArtRequest(user string, stamp artStamp, name, key string, cache art.CatalogCache, memo artMemo) (artConfig, artPlay, error) {
	c, play, err := r.liveArt(user, stamp.Epoch)
	if err != nil || play.stamp != stamp {
		return artConfig{}, artPlay{}, err
	}
	now := r.Now().UnixMilli()
	slot := c.slot(name, play.meta, memo.forPlay(play, now), r.ArtFetch != nil)
	if cache.EffectiveSlot(slot, now).Key() != key {
		return artConfig{}, artPlay{}, err
	}
	return c, play, nil
}

func (r Runtime) resolveArt(user string, c artConfig, p artPlay, name string, slot art.CatalogSlot, memo artMemo, cache *art.CatalogCache) (art.CatalogEvidence, bool, error) {
	if name == art.NativeProvider {
		e := c.native.Lookup(user, p.meta, slot.Current, func() int64 { return r.Now().UnixMilli() })
		return e, false, nil
	}
	b, err := cache.ReservePacing(slot.Request, r.Now().UnixMilli())
	if err != nil {
		return art.CatalogEvidence{}, false, err
	}
	paced := b != nil
	if paced {
		if err := r.KV.Set(catalogKey, b); err != nil {
			return art.CatalogEvidence{}, false, fmt.Errorf("reserve artwork pace: %w", err)
		}
		_, live, err := r.liveArtRequest(user, p.stamp, name, slot.Key(), *cache, memo)
		if err != nil || live.stamp.PlaySeq == 0 {
			return art.CatalogEvidence{}, false, err
		}
	}
	reserved := *cache
	o := slot.Request.Resolve(r.ArtFetch)
	now := r.Now().UnixMilli()
	var share bool
	if slot.Share && o.Shareable() {
		settings := r.artConfig()
		if settings.policyID != p.stamp.Policy {
			memo = artMemo{}
		}
		live := cache.EffectiveSlot(settings.slot(name, p.meta, memo.forPlay(p, now), r.ArtFetch != nil), now)
		share = live.Share && live.Key() != "" && live.Key() == slot.Key()
	}
	ok, err := r.ready(p.stamp.Epoch)
	if err != nil || !ok {
		return art.CatalogEvidence{}, false, err
	}
	b, err = cache.Record(o.WithSharing(share), now)
	if err != nil {
		return art.CatalogEvidence{}, false, err
	}
	if b != nil {
		if err := r.KV.Set(catalogKey, b); err != nil {
			saveErr := fmt.Errorf("save artwork catalog: %w", err)
			if paced && o.Result().WaitMs > 0 {
				saveErr = errors.Join(saveErr, r.keepArtCooldown(p.stamp.Epoch, reserved, o, now))
			}
			return art.CatalogEvidence{}, false, saveErr
		}
	}
	return o.Evidence(slot.Current, now), share && b != nil, nil
}

func (r Runtime) keepArtCooldown(epoch string, cache art.CatalogCache, o art.CatalogObservation, now int64) error {
	ok, err := r.ready(epoch)
	if err != nil || !ok {
		return err
	}
	b, err := cache.Record(o.WithSharing(false), now)
	if err != nil || b == nil {
		return err
	}
	if err := r.KV.Set(catalogKey, b); err != nil {
		return fmt.Errorf("save artwork cooldown: %w", err)
	}
	return nil
}
