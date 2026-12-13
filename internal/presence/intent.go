package presence

import (
	"maps"
	"math"
	"slices"
)

type Report struct {
	Player, TrackID, State string
	Track                  Track
	// source unix ms. callback time would give a queued play its time in the queue back
	AtMs       int64
	PositionMs int64
	Rate       float64
}

type Intent struct {
	Epoch       string
	Seq         uint64
	PlaySeq     uint64 `json:",omitzero"` // saved intents from before play sequencing get one on fresh playback
	Playing     bool
	Report      Report
	StopUntilMs int64     `json:",omitzero"`
	Burst       skipBurst `json:",omitzero"`
	Displaced   map[string]DisplacedPlay
	Terminals   []terminalWatermark `json:",omitempty"`
}

type DisplacedPlay struct {
	TrackID string
	AtMs    int64
	UntilMs int64
	Ended   bool
}

type terminalWatermark struct {
	Player, TrackID string
	AtMs            int64
}

// ApplyReport reports whether to save the result. Watermark-only updates leave Seq alone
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
	sameDisplacedTrack := displaced && old.TrackID == r.TrackID
	var displacedUntil int64
	var newPlay bool
	switch r.State {
	case "paused", "stopped", "expired":
		if !owner {
			if !sameDisplacedTrack {
				return next.recordTerminal(r)
			}
			if r.AtMs < old.AtMs || (old.Ended && r.AtMs == old.AtMs) {
				return cur, false
			}
			old.AtMs, old.Ended = r.AtMs, true
			next.Displaced = maps.Clone(next.Displaced)
			next.Displaced[r.Player] = old
			return next, true
		}
		endsHold := next.StopUntilMs != 0 && r.State != "stopped"
		if r.AtMs < next.Report.AtMs || (!next.Playing && r.AtMs == next.Report.AtMs && !endsHold) {
			return cur, false
		}
		next.Playing = false
	case "starting", "playing":
		if _, _, _, ok := playClock(r); !ok {
			return cur, false
		}
		if displaced && r.AtMs < old.AtMs {
			return cur, false
		}
		if at := next.terminalIndex(r); at >= 0 && r.AtMs < next.Terminals[at].AtMs {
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
		// delivery order is all we've got
		if r.AtMs < next.Report.AtMs || (next.Playing && next.Report == r) {
			return cur, false
		}
		if next.Playing && next.Report.Player != r.Player {
			_, _, displacedUntil, _ = playClock(next.Report)
		}
		newPlay = next.PlaySeq == 0 || !owner || !next.PlayingAt(r.AtMs)
		next.Playing = true
	default:
		return cur, false
	}

	// once the owner catches up, its source stamp already rejects these older plays
	next.Terminals = slices.DeleteFunc(slices.Clone(next.Terminals), func(mark terminalWatermark) bool {
		return mark.AtMs <= r.AtMs
	})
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
	if r.State != "stopped" {
		next.StopUntilMs = 0
	}
	if next.Playing || cur.Playing || (cur.Epoch == epoch && cur.StopUntilMs != 0 && next.StopUntilMs == 0) {
		next.Seq++
	}
	if newPlay {
		next.PlaySeq = next.Seq
	}
	return next, true
}

func (i Intent) terminalIndex(r Report) int {
	return slices.IndexFunc(i.Terminals, func(mark terminalWatermark) bool {
		return mark.Player == r.Player && mark.TrackID == r.TrackID
	})
}

func (i Intent) recordTerminal(r Report) (Intent, bool) {
	if r.AtMs <= i.Report.AtMs {
		return i, false
	}
	at := i.terminalIndex(r)
	if at >= 0 && r.AtMs <= i.Terminals[at].AtMs {
		return i, false
	}
	// expiry gets stamped at eviction, so it can be ahead of an unrelated play
	i.Terminals = slices.Clone(i.Terminals)
	mark := terminalWatermark{Player: r.Player, TrackID: r.TrackID, AtMs: r.AtMs}
	if at < 0 {
		i.Terminals = append(i.Terminals, mark)
	} else {
		i.Terminals[at] = mark
	}
	return i, true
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
