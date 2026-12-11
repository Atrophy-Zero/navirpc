package presence

import (
	"maps"
	"math"
)

type Report struct {
	Player, TrackID, State string
	Track                  Track
	// source unix ms. check for future stamps before the unit conversion
	// using callback time here buys a queued play another ten minutes
	AtMs       int64
	PositionMs int64
	Rate       float64
}

type Intent struct {
	Epoch     string
	Seq       uint64
	Playing   bool
	Report    Report
	Displaced map[string]DisplacedPlay
}

type DisplacedPlay struct {
	TrackID string
	AtMs    int64
	UntilMs int64
	Ended   bool
}

// ApplyReport reports whether to save the result. Displaced-player updates leave Seq alone
func ApplyReport(cur Intent, r Report, epoch string) (Intent, bool) {
	if epoch == "" || r.Player == "" || r.TrackID == "" || r.AtMs <= 0 {
		return cur, false
	}
	next := cur
	if next.Epoch != epoch {
		next = Intent{Epoch: epoch}
	}
	r.Rate = playbackRate(r.Rate)
	owner := next.Report.Player == r.Player && next.Report.TrackID == r.TrackID
	old, displaced := next.Displaced[r.Player]
	if displaced && r.AtMs < old.AtMs {
		return cur, false
	}
	sameDisplacedTrack := displaced && old.TrackID == r.TrackID
	var displacedUntil int64
	switch r.State {
	case "paused", "stopped", "expired":
		// Navidrome stamps expiry at eviction, which can be well after a device switch
		if !owner {
			if !sameDisplacedTrack || (old.Ended && r.AtMs == old.AtMs) {
				return cur, false
			}
			old.AtMs, old.Ended = r.AtMs, true
			next.Displaced = maps.Clone(next.Displaced)
			next.Displaced[r.Player] = old
			return next, true
		}
		if !next.Playing || r.AtMs < next.Report.AtMs {
			return cur, false
		}
		next.Playing = false
	case "starting", "playing":
		if _, _, _, ok := playClock(r); !ok {
			return cur, false
		}
		if sameDisplacedTrack && r.State == "playing" && !old.Ended && r.AtMs < old.UntilMs {
			if r.AtMs == old.AtMs {
				return cur, false
			}
			old.AtMs = r.AtMs
			next.Displaced = maps.Clone(next.Displaced)
			next.Displaced[r.Player] = old
			return next, true
		}
		// Navidrome hands us ties a second wide. delivery order is all we've got
		if r.AtMs < next.Report.AtMs || (next.Playing && next.Report == r) {
			return cur, false
		}
		if next.Playing && next.Report.Player != r.Player {
			_, _, displacedUntil, _ = playClock(next.Report)
		}
		next.Playing = true
	default:
		return cur, false
	}

	next.Displaced = maps.Clone(next.Displaced)
	for player, play := range next.Displaced {
		if play.UntilMs <= r.AtMs && play.AtMs <= r.AtMs {
			delete(next.Displaced, player)
		}
	}
	if next.Playing {
		delete(next.Displaced, r.Player)
		if displacedUntil > r.AtMs {
			if next.Displaced == nil {
				next.Displaced = make(map[string]DisplacedPlay)
			}
			next.Displaced[next.Report.Player] = DisplacedPlay{
				TrackID: next.Report.TrackID,
				AtMs:    next.Report.AtMs,
				UntilMs: displacedUntil,
			}
		}
	}
	next.Report = r
	next.Seq++
	return next, true
}

// PlayingAt checks the source deadline. The caller still has to check the load epoch
func (i Intent) PlayingAt(nowMs int64) bool {
	if !i.Playing {
		return false
	}
	_, _, expires, ok := playClock(i.Report)
	return ok && nowMs < expires
}

func playbackRate(rate float64) float64 {
	if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return 1
	}
	return rate
}

func playClock(r Report) (start, end, expires int64, ok bool) {
	const (
		endGraceMs     = 30_000
		streamExpiryMs = 600_000
	)
	if r.AtMs <= 0 {
		return 0, 0, 0, false
	}
	rate := playbackRate(r.Rate)
	duration := r.Track.DurationMs
	pos := max(r.PositionMs, 0)
	if duration > 0 {
		pos = min(pos, duration)
	}
	elapsed := float64(pos) / rate
	// max int64 rounds up in float64. dont let the cast pick a timestamp
	if elapsed >= 1<<63 {
		return 0, 0, 0, false
	}
	start = r.AtMs - int64(elapsed)
	if duration <= 0 {
		if r.AtMs > math.MaxInt64-streamExpiryMs {
			return 0, 0, 0, false
		}
		return start, 0, r.AtMs + streamExpiryMs, true
	}
	remaining := float64(duration-pos) / rate
	if remaining >= 1<<63 || int64(remaining) > math.MaxInt64-r.AtMs-endGraceMs {
		return 0, 0, 0, false
	}
	end = r.AtMs + int64(remaining)
	return start, end, end + endGraceMs, true
}
