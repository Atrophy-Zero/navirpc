package art

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"path"
	"slices"
	"strings"

	"atrophy/navirpc/internal/cardurl"
)

const (
	catalogCacheVersion = 1
	catalogMaxEntries   = 128
	catalogMaxBytes     = 256 << 10
	catalogHitMs        = 24 * 60 * 60 * 1000
	catalogMissMs       = 10 * 60 * 1000
)

var catalogBackoffMs = [...]int64{15_000, 30_000, 60_000, 120_000, 300_000}

type CatalogCache struct {
	data catalogSnapshot
}

type catalogSnapshot struct {
	Version   int               `json:"v"`
	Entries   []CatalogEvidence `json:"entries,omitempty"`
	Cooldowns map[string]int64  `json:"cooldowns,omitempty"`
}

type CatalogEvidence struct {
	Key            string  `json:"key"`
	State          Outcome `json:"state"`
	URL            string  `json:"url,omitempty"`
	ReleaseGroupID string  `json:"rgid,omitempty"`
	DueMs          int64   `json:"due"`
	ExpiresMs      int64   `json:"expires"`
	Failures       int     `json:"failures,omitzero"`
}

type CatalogSlot struct {
	Request          CatalogRequest
	Current          CatalogEvidence
	Discovery        CatalogRequest
	DiscoveryCurrent CatalogEvidence
	Share            bool
	native           string
	discoveryUntilMs int64
	discoveryLocal   bool
}

func (s CatalogSlot) IsDiscovery() bool { return s.Request.source == musicBrainzSource }

func (s CatalogSlot) Key() string {
	if s.native != "" {
		return s.native
	}
	return s.Request.key
}

type CatalogPlan struct {
	Image        string
	ImageIndex   int
	ImageUntilMs int64
	ImageLocal   bool
	LookupIndex  int
	RecheckMs    int64
}

func (c CatalogCache) EffectiveSlot(s CatalogSlot, nowMs int64) CatalogSlot {
	if s.Discovery.key == "" {
		return s
	}
	search := CatalogSlot{Request: s.Discovery, Current: s.DiscoveryCurrent, Share: s.Share}
	if hit, _, local := c.observations(search, nowMs); hit.State == Hit {
		s.Request = prepareCAA(Meta{RGID: hit.ReleaseGroupID}, CatalogInputs{})
		s.discoveryUntilMs, s.discoveryLocal = hit.ExpiresMs, local
		return s
	}
	return search
}

// Plan takes permitted slots in order. Pass current evidence only after checking the listener's play
// stamp. A -1 index means no choice at that boundary, a zero recheck means nothing is waiting
func (c CatalogCache) Plan(slots []CatalogSlot, nowMs int64, fallback string) CatalogPlan {
	p := CatalogPlan{Image: fallback, ImageIndex: -1, LookupIndex: -1}
	for i, raw := range slots {
		slot := c.EffectiveSlot(raw, nowMs)
		if slot.Key() == "" {
			continue
		}
		if slot.discoveryUntilMs != 0 {
			p.recheck(slot.discoveryUntilMs)
		}
		e, shared, local := c.observations(slot, nowMs)
		if e.State == Hit && e.URL != "" {
			p.Image, p.ImageIndex, p.ImageUntilMs = e.URL, i, e.ExpiresMs
			if slot.discoveryUntilMs != 0 {
				p.ImageUntilMs = min(p.ImageUntilMs, slot.discoveryUntilMs)
			}
			p.ImageLocal = local || slot.discoveryLocal
			p.recheck(p.ImageUntilMs)
			break
		}
		if due := max(e.DueMs, shared.DueMs, c.data.Cooldowns[slot.Request.source]); due > nowMs {
			p.recheck(due)
		} else if p.LookupIndex == -1 {
			p.LookupIndex = i
		}
	}
	return p
}

func (c CatalogCache) observations(s CatalogSlot, nowMs int64) (e, shared CatalogEvidence, local bool) {
	validImage := catalogImage
	if s.native != "" {
		validImage = httpsImage
	}
	if s.Current.activeFor(s.Key(), nowMs, validImage) {
		e = s.Current
	}
	if e.State == Hit {
		return e, CatalogEvidence{}, true
	}
	if s.Share {
		shared = c.entry(s.Key(), nowMs)
		if shared.State == Hit {
			e = shared
		}
	}
	return e, shared, false
}

func (p *CatalogPlan) recheck(at int64) {
	if p.RecheckMs == 0 || at < p.RecheckMs {
		p.RecheckMs = at
	}
}

func (c CatalogCache) entry(key string, nowMs int64) CatalogEvidence {
	for _, e := range c.data.Entries {
		if e.Key == key && e.ExpiresMs > nowMs {
			return e
		}
	}
	return CatalogEvidence{}
}

func DecodeCatalogCache(b []byte) (CatalogCache, error) {
	var d catalogSnapshot
	badCache := errors.New("invalid artwork catalog cache")
	if len(b) > catalogMaxBytes || json.Unmarshal(b, &d) != nil ||
		d.Version != catalogCacheVersion || len(d.Entries) > catalogMaxEntries {
		return CatalogCache{}, badCache
	}
	seen := make(map[string]bool, len(d.Entries))
	for _, e := range d.Entries {
		if !e.validShared() || seen[e.Key] {
			return CatalogCache{}, badCache
		}
		seen[e.Key] = true
	}
	for source, until := range d.Cooldowns {
		if !knownCatalogSource(source) || until <= 0 {
			return CatalogCache{}, badCache
		}
	}
	return CatalogCache{data: d}, nil
}

func knownCatalogSource(source string) bool {
	return source == musicBrainzSource || catalogs[source] != nil
}

func (e CatalogEvidence) validShared() bool {
	source, digest, _ := strings.Cut(e.Key, ":")
	if !knownCatalogSource(source) || len(digest) != hex.EncodedLen(32) || !e.valid() {
		return false
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return false
	}
	if e.State == Hit {
		return sharedCatalogHit(source, e.Key, e.ReleaseGroupID, e.URL)
	}
	return source != AudioDBProvider
}

func catalogHit(source, id, image string) bool {
	if source == musicBrainzSource {
		return image == "" && groupID.MatchString(id) && id == strings.ToLower(id)
	}
	return id == "" && image != ""
}

func sharedCatalogHit(source, key, id, image string) bool {
	return catalogHit(source, id, image) && (source == musicBrainzSource || shareableCover(source, key, image))
}

func shareableCover(source, key, raw string) bool {
	if source == caaSource {
		return sharedCAAFront(key, raw)
	}
	u, ok := cardurl.ParseWeb(raw)
	if !ok || u.Scheme != "https" || u.Port() != "" || strings.ContainsAny(raw, "?#%") || path.Clean(u.Path) != u.Path {
		return false
	}
	switch source {
	case "itunes":
		asset, ok := strings.CutPrefix(u.Path, "/image/thumb/")
		return strings.EqualFold(u.Hostname(), "is1-ssl.mzstatic.com") && ok && asset != ""
	case "lastfm":
		return strings.EqualFold(u.Hostname(), "lastfm.freetls.fastly.net") && lastFMImagePath.MatchString(u.Path) && !lastFMPlaceholder(u.Path)
	case AudioDBProvider:
		return strings.EqualFold(u.Hostname(), "r2.theaudiodb.com") && audioDBImage.MatchString(u.Path)
	default:
		return false
	}
}

func (e CatalogEvidence) activeFor(key string, nowMs int64, validImage func(string) bool) bool {
	if key == "" || e.Key != key || e.ExpiresMs <= nowMs || !e.valid() {
		return false
	}
	source, _, _ := strings.Cut(key, ":")
	return e.State != Hit || (catalogHit(source, e.ReleaseGroupID, e.URL) && (e.URL == "" || validImage(e.URL)))
}

func (e CatalogEvidence) valid() bool {
	if e.DueMs <= 0 || e.ExpiresMs < e.DueMs {
		return false
	}
	switch e.State {
	case Hit:
		return (e.URL == "") != (e.ReleaseGroupID == "") && e.Failures == 0 && e.ExpiresMs == e.DueMs
	case Miss:
		return e.URL == "" && e.ReleaseGroupID == "" && e.Failures == 0 && e.ExpiresMs == e.DueMs
	case Temporary:
		return e.URL == "" && e.ReleaseGroupID == "" && e.Failures >= 1 && e.Failures <= len(catalogBackoffMs)
	default:
		return false
	}
}

// Evidence keeps a lookup usable on the current play even when it can't go in the shared cache
func (o CatalogObservation) Evidence(previous CatalogEvidence, nowMs int64) CatalogEvidence {
	return evidence(o.key, o.result, previous, nowMs)
}

func evidence(key string, result Result, previous CatalogEvidence, nowMs int64) CatalogEvidence {
	if key == "" {
		return CatalogEvidence{}
	}
	e := CatalogEvidence{Key: key, State: result.State}
	switch result.State {
	case Hit:
		e.URL = result.URL
		e.ReleaseGroupID = result.ReleaseGroupID
		e.DueMs = catalogDeadline(nowMs, catalogHitMs)
		e.ExpiresMs = e.DueMs
	case Miss:
		e.DueMs = catalogDeadline(nowMs, catalogMissMs)
		e.ExpiresMs = e.DueMs
	case Temporary:
		e.Failures = 1
		if previous.State == Temporary && previous.Key == key && previous.ExpiresMs > nowMs && previous.valid() {
			e.Failures = min(previous.Failures+1, len(catalogBackoffMs))
		}
		e.DueMs = catalogDeadline(nowMs, max(catalogBackoffMs[e.Failures-1], result.WaitMs))
		// a retry coming due doesnt erase the last failure, otherwise every retry starts at 15s
		e.ExpiresMs = catalogDeadline(e.DueMs, catalogHitMs)
	default:
		return CatalogEvidence{}
	}
	return e
}

func (o CatalogObservation) Shareable() bool {
	if o.key == "" || o.result.playLocal {
		return false
	}
	switch o.result.State {
	case Hit:
		return sharedCatalogHit(o.source, o.key, o.result.ReleaseGroupID, o.result.URL)
	case Miss, Temporary:
		return o.source != AudioDBProvider
	default:
		return false
	}
}

func (c *CatalogCache) ReservePacing(req CatalogRequest, nowMs int64) ([]byte, error) {
	if req.key == "" || req.paceMs <= 0 {
		return nil, nil
	}
	b, err := c.record(req.source, CatalogEvidence{}, nowMs, catalogDeadline(nowMs, req.paceMs))
	if err == nil && b == nil {
		return nil, errors.New("artwork pace unavailable")
	}
	return b, err
}

// Record returns the whole bounded snapshot for the serial writer, or nil when there's no change
func (c *CatalogCache) Record(o CatalogObservation, nowMs int64) ([]byte, error) {
	var row CatalogEvidence
	if o.share && o.Shareable() {
		row = o.Evidence(c.entry(o.key, nowMs), nowMs)
	}
	wait := o.paceMs
	if o.result.State == Temporary && !o.result.playLocal {
		wait = max(wait, o.result.WaitMs)
	}
	var cooldown int64
	if o.source != "" && wait > 0 {
		cooldown = catalogDeadline(nowMs, wait)
	}
	return c.record(o.source, row, nowMs, cooldown)
}

func (c *CatalogCache) record(source string, row CatalogEvidence, nowMs, cooldown int64) ([]byte, error) {
	// back off still applies to the next album, even with sharing off
	if row.Key == "" && cooldown <= c.data.Cooldowns[source] {
		return nil, nil
	}
	next := catalogSnapshot{Version: catalogCacheVersion, Cooldowns: make(map[string]int64)}
	for source, until := range c.data.Cooldowns {
		if until > nowMs {
			next.Cooldowns[source] = until
		}
	}
	if cooldown > nowMs {
		next.Cooldowns[source] = max(next.Cooldowns[source], cooldown)
	}
	for _, old := range c.data.Entries {
		if old.Key != row.Key && old.ExpiresMs > nowMs {
			next.Entries = append(next.Entries, old)
		}
	}
	if row.Key != "" {
		next.Entries = append(next.Entries, row)
	}
	next.Entries = slices.Delete(next.Entries, 0, max(0, len(next.Entries)-catalogMaxEntries))
	b, err := next.bounded()
	if err != nil || b == nil {
		return nil, err
	}
	c.data = next
	return b, nil
}

func (d *catalogSnapshot) bounded() ([]byte, error) {
	b, err := json.Marshal(d)
	if err != nil || len(b) <= catalogMaxBytes {
		return b, err
	}
	size, drop := len(b), 0
	for size > catalogMaxBytes && drop < len(d.Entries)-1 {
		old, err := json.Marshal(d.Entries[drop])
		if err != nil {
			return nil, err
		}
		size -= len(old) + 1
		drop++
	}
	if size > catalogMaxBytes {
		return nil, nil
	}
	d.Entries = slices.Delete(d.Entries, 0, drop)
	return json.Marshal(d)
}

func catalogDeadline(now, wait int64) int64 {
	if now > math.MaxInt64-wait {
		return math.MaxInt64
	}
	return now + wait
}
