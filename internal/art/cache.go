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
	Key       string  `json:"key"`
	State     Outcome `json:"state"`
	URL       string  `json:"url,omitempty"`
	DueMs     int64   `json:"due"`
	ExpiresMs int64   `json:"expires"`
	Failures  int     `json:"failures,omitzero"`
}

type CatalogSlot struct {
	Request CatalogRequest
	Current CatalogEvidence
	Share   bool
	native  string
}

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
	LookupIndex  int
	RecheckMs    int64
}

// Plan takes permitted slots in order. Pass current evidence only after checking the listener's play
// stamp. A -1 index means no choice at that boundary, a zero recheck means nothing is waiting
func (c CatalogCache) Plan(slots []CatalogSlot, nowMs int64, fallback string) CatalogPlan {
	p := CatalogPlan{Image: fallback, ImageIndex: -1, LookupIndex: -1}
	for i, slot := range slots {
		req := slot.Request
		key, validImage := slot.Key(), catalogImage
		if slot.native != "" {
			validImage = httpsImage
		}
		if key == "" {
			continue
		}
		var e, shared CatalogEvidence
		if slot.Current.activeFor(key, nowMs, validImage) {
			e = slot.Current
		}
		if e.State != Hit && slot.Share {
			shared = c.entry(req.key, nowMs)
			if shared.State == Hit {
				e = shared
			}
		}
		if e.State == Hit {
			p.Image, p.ImageIndex, p.ImageUntilMs = e.URL, i, e.ExpiresMs
			p.recheck(e.ExpiresMs)
			break
		}
		if due := max(e.DueMs, shared.DueMs, c.data.Cooldowns[req.source]); due > nowMs {
			p.recheck(due)
		} else if p.LookupIndex == -1 {
			p.LookupIndex = i
		}
	}
	return p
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
		if catalogs[source] == nil || until <= 0 {
			return CatalogCache{}, badCache
		}
	}
	return CatalogCache{data: d}, nil
}

func (e CatalogEvidence) validShared() bool {
	source, digest, _ := strings.Cut(e.Key, ":")
	if catalogs[source] == nil || len(digest) != hex.EncodedLen(32) || !e.valid() {
		return false
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return false
	}
	if e.State == Hit {
		return shareableCover(source, e.Key, e.URL)
	}
	return source != AudioDBProvider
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
	return key != "" && e.Key == key && e.ExpiresMs > nowMs && e.valid() &&
		(e.State != Hit || validImage(e.URL))
}

func (e CatalogEvidence) valid() bool {
	if e.DueMs <= 0 || e.ExpiresMs < e.DueMs {
		return false
	}
	switch e.State {
	case Hit:
		return e.URL != "" && e.Failures == 0 && e.ExpiresMs == e.DueMs
	case Miss:
		return e.URL == "" && e.Failures == 0 && e.ExpiresMs == e.DueMs
	case Temporary:
		return e.URL == "" && e.Failures >= 1 && e.Failures <= len(catalogBackoffMs)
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
		return shareableCover(o.source, o.key, o.result.URL)
	case Miss, Temporary:
		return o.source != AudioDBProvider
	default:
		return false
	}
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
	// back off still applies to the next album, even with sharing off
	if row.Key == "" && cooldown <= c.data.Cooldowns[o.source] {
		return nil, nil
	}
	next := catalogSnapshot{Version: catalogCacheVersion, Cooldowns: make(map[string]int64)}
	for source, until := range c.data.Cooldowns {
		if until > nowMs {
			next.Cooldowns[source] = until
		}
	}
	if cooldown > nowMs {
		next.Cooldowns[o.source] = max(next.Cooldowns[o.source], cooldown)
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
