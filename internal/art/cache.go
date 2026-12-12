package art

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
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
	Version   int              `json:"v"`
	Entries   []catalogEntry   `json:"entries,omitempty"`
	Cooldowns map[string]int64 `json:"cooldowns,omitempty"`
}

type catalogEntry struct {
	Key       string  `json:"key"`
	State     Outcome `json:"state"`
	URL       string  `json:"url,omitempty"`
	DueMs     int64   `json:"due"`
	ExpiresMs int64   `json:"expires"`
	Failures  int     `json:"failures,omitzero"`
}

type CatalogPlan struct {
	Image       string
	ImageIndex  int
	LookupIndex int
	RecheckMs   int64
}

// Plan takes the currently permitted requests in order. An index of -1 means no
// catalog choice at that boundary. RecheckMs is zero when nothing is waiting
func (c CatalogCache) Plan(requests []CatalogRequest, nowMs int64, fallback string) CatalogPlan {
	p := CatalogPlan{Image: fallback, ImageIndex: -1, LookupIndex: -1}
	for i, req := range requests {
		if req.key == "" {
			continue
		}
		e := c.entry(req.key, nowMs)
		if e.State == Hit {
			p.Image, p.ImageIndex = e.URL, i
			p.recheck(e.ExpiresMs)
			break
		}
		if due := max(e.DueMs, c.data.Cooldowns[req.source]); due > nowMs {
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

func (c CatalogCache) entry(key string, nowMs int64) catalogEntry {
	for _, e := range c.data.Entries {
		if e.Key == key && e.ExpiresMs > nowMs {
			return e
		}
	}
	return catalogEntry{}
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
		if !e.valid() || seen[e.Key] {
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

func (e catalogEntry) valid() bool {
	source, digest, _ := strings.Cut(e.Key, ":")
	if catalogs[source] == nil || len(digest) != hex.EncodedLen(32) || e.DueMs <= 0 || e.ExpiresMs < e.DueMs {
		return false
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return false
	}
	switch e.State {
	case Hit:
		return e.Failures == 0 && e.ExpiresMs == e.DueMs && cacheableImage(e.URL)
	case Miss:
		return e.URL == "" && e.Failures == 0 && e.ExpiresMs == e.DueMs
	case Temporary:
		return e.URL == "" && e.Failures >= 1 && e.Failures <= len(catalogBackoffMs)
	default:
		return false
	}
}

// Record returns the whole bounded snapshot for the serial writer, or nil when
// the observation can't be shared. A failed KV write still belongs to the caller
func (c *CatalogCache) Record(o CatalogObservation, nowMs int64) ([]byte, error) {
	if o.key == "" {
		return nil, nil
	}
	e := catalogEntry{Key: o.key, State: o.result.State}
	switch o.result.State {
	case Hit:
		if len(o.result.URL) > catalogMaxBytes || !cacheableImage(o.result.URL) {
			return nil, nil
		}
		e.URL = o.result.URL
		e.DueMs = catalogDeadline(nowMs, catalogHitMs)
		e.ExpiresMs = e.DueMs
	case Miss:
		e.DueMs = catalogDeadline(nowMs, catalogMissMs)
		e.ExpiresMs = e.DueMs
	case Temporary:
		old := c.entry(o.key, nowMs)
		e.Failures = min(old.Failures+1, len(catalogBackoffMs))
		e.DueMs = catalogDeadline(nowMs, max(catalogBackoffMs[e.Failures-1], o.result.WaitMs))
		// a retry coming due doesnt erase the last failure, otherwise every retry starts at 15s
		e.ExpiresMs = catalogDeadline(e.DueMs, catalogHitMs)
	default:
		return nil, nil
	}
	next := catalogSnapshot{Version: catalogCacheVersion, Cooldowns: make(map[string]int64)}
	for source, until := range c.data.Cooldowns {
		if until > nowMs {
			next.Cooldowns[source] = until
		}
	}
	if o.result.State == Temporary && o.result.WaitMs > 0 {
		next.Cooldowns[o.source] = max(next.Cooldowns[o.source], catalogDeadline(nowMs, o.result.WaitMs))
	}
	for _, old := range c.data.Entries {
		if old.Key != e.Key && old.ExpiresMs > nowMs {
			next.Entries = append(next.Entries, old)
		}
	}
	next.Entries = append(next.Entries, e)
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

func cacheableImage(raw string) bool {
	u, ok := cardurl.ParseWeb(raw)
	if !ok || u.Scheme != "https" || !catalogHostname(u.Hostname()) {
		return false
	}
	// leave query-bearing refs out of KV, no good way to tell a harmless option from a signature here
	return u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func catalogDeadline(now, wait int64) int64 {
	if now > math.MaxInt64-wait {
		return math.MaxInt64
	}
	return now + wait
}
