package presence

import (
	"math"
	"testing"
)

const reportEpoch = "load-2"

func ownerReport(player, track, state string, at int64) Report {
	return Report{
		Player: player, TrackID: track, State: state, AtMs: at, Rate: 1,
		Track: Track{DurationMs: 240_000},
	}
}

func TestOwnerReport_DisplacedPlayerCannotClear(t *testing.T) {
	cur, _ := ApplyReport(Intent{}, ownerReport("laptop", "a", "starting", 100_000), reportEpoch)
	phone, _ := ApplyReport(cur, ownerReport("phone", "b", "playing", 101_000), reportEpoch)
	if !phone.Playing || phone.Report.Player != "phone" || phone.Displaced["laptop"].UntilMs != 370_000 {
		t.Fatalf("takeover: %+v", phone)
	}
	progress, changed := ApplyReport(phone, ownerReport("laptop", "a", "playing", 102_000), reportEpoch)
	if !changed || progress.Seq != phone.Seq || progress.Report != phone.Report ||
		progress.Displaced["laptop"].UntilMs != 370_000 {
		t.Fatalf("displaced progress: %+v", progress)
	}
	if next, changed := ApplyReport(progress, ownerReport("phone", "a", "expired", 103_000), reportEpoch); !changed ||
		next.Report != progress.Report || next.Seq != progress.Seq || !next.Playing {
		t.Fatalf("stale track cleared: %+v", next)
	}
	next, changed := ApplyReport(progress, ownerReport("laptop", "a", "stopped", 104_000), reportEpoch)
	if !changed || next.Seq != phone.Seq || !next.Playing || next.Report != phone.Report ||
		len(next.Displaced) != 1 || next.Displaced["laptop"] == progress.Displaced["laptop"] {
		t.Fatalf("displaced stop: before=%+v after=%+v", phone, next)
	}
	clear, changed := ApplyReport(next, ownerReport("phone", "b", "paused", 105_000), reportEpoch)
	if !changed || clear.Playing || clear.Report.Player != "phone" || clear.Seq != phone.Seq+1 {
		t.Fatalf("clear: %+v", clear)
	}
}

func TestOwnerReport_PauseDoesNotRestore(t *testing.T) {
	laptop, _ := ApplyReport(Intent{}, ownerReport("laptop", "a", "playing", 100_000), reportEpoch)
	phone, _ := ApplyReport(laptop, ownerReport("phone", "b", "starting", 101_000), reportEpoch)
	clear, changed := ApplyReport(phone, ownerReport("phone", "b", "paused", 102_000), reportEpoch)
	if !changed || clear.Playing || len(clear.Displaced) != 1 {
		t.Fatalf("pause: %+v", clear)
	}
	if next, _ := ApplyReport(clear, ownerReport("laptop", "a", "playing", 103_000), reportEpoch); next.Playing || next.Seq != clear.Seq {
		t.Fatalf("displaced progress after pause: %+v", next)
	}
}

func TestOwnerReport_DisplacedStopRejectsOlderProgress(t *testing.T) {
	laptop, _ := ApplyReport(Intent{}, ownerReport("laptop", "a", "playing", 100_000), reportEpoch)
	phone, _ := ApplyReport(laptop, ownerReport("phone", "b", "playing", 101_000), reportEpoch)
	stopped, _ := ApplyReport(phone, ownerReport("laptop", "a", "stopped", 104_000), reportEpoch)
	if next, changed := ApplyReport(stopped, ownerReport("laptop", "a", "playing", 103_000), reportEpoch); changed || next.Report != phone.Report {
		t.Fatalf("progress predates stop: %+v", next)
	}
	resume := ownerReport("laptop", "a", "playing", 104_000)
	if next, changed := ApplyReport(stopped, resume, reportEpoch); !changed || !next.Playing || next.Report != resume {
		t.Fatalf("same second resume: %+v", next)
	}
}

func TestOwnerReport_DisplacedPauseUsesPlayersClock(t *testing.T) {
	laptop, _ := ApplyReport(Intent{}, ownerReport("laptop", "a", "playing", 100_000), reportEpoch)
	phone, _ := ApplyReport(laptop, ownerReport("phone", "b", "playing", 101_000), reportEpoch)
	phone, _ = ApplyReport(phone, ownerReport("phone", "b", "playing", 104_000), reportEpoch)
	paused, changed := ApplyReport(phone, ownerReport("laptop", "a", "paused", 102_000), reportEpoch)
	if !changed || paused.Report != phone.Report || paused.Seq != phone.Seq {
		t.Fatalf("displaced pause: %+v", paused)
	}
	resume := ownerReport("laptop", "a", "playing", 105_000)
	if next, changed := ApplyReport(paused, resume, reportEpoch); !changed || !next.Playing || next.Report != resume {
		t.Fatalf("resume after displaced pause: %+v", next)
	}
}

func TestOwnerReport_FreshPlayTakesOver(t *testing.T) {
	laptop, _ := ApplyReport(Intent{}, ownerReport("laptop", "a", "playing", 100_000), reportEpoch)
	phone, _ := ApplyReport(laptop, ownerReport("phone", "b", "playing", 101_000), reportEpoch)
	paused, _ := ApplyReport(phone, ownerReport("laptop", "a", "paused", 102_000), reportEpoch)
	for _, tt := range []struct {
		name          string
		cur           Intent
		r             Report
		epoch         string
		wantDisplaced int
	}{
		{"restart", phone, ownerReport("laptop", "a", "starting", 103_000), reportEpoch, 1},
		{"new track", phone, ownerReport("laptop", "c", "playing", 103_000), reportEpoch, 1},
		{"resume", paused, ownerReport("laptop", "a", "playing", 103_000), reportEpoch, 1},
		{"past prior deadline", phone, ownerReport("laptop", "a", "playing", 370_000), reportEpoch, 1},
		{"prune old device", phone, ownerReport("tablet", "d", "starting", 370_000), reportEpoch, 1},
		{"new load", phone, ownerReport("laptop", "a", "playing", 103_000), "load-3", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next, changed := ApplyReport(tt.cur, tt.r, tt.epoch)
			if !changed || !next.Playing || next.Report != tt.r || next.Epoch != tt.epoch {
				t.Fatalf("takeover: %+v", next)
			}
			if _, found := next.Displaced[tt.r.Player]; found {
				t.Fatalf("owner still displaced: %+v", next)
			}
			if len(next.Displaced) != tt.wantDisplaced {
				t.Fatalf("old displacement: %+v", next.Displaced)
			}
		})
	}
}

func TestOwnerReport_OrdersBySourceThenDelivery(t *testing.T) {
	phone, _ := ApplyReport(Intent{}, ownerReport("phone", "a", "starting", 100_000), reportEpoch)
	r := ownerReport("laptop", "b", "playing", 100_000)
	laptop, changed := ApplyReport(phone, r, reportEpoch)
	if !changed || laptop.Report != r || laptop.Seq != phone.Seq+1 {
		t.Fatalf("same second takeover: %+v", laptop)
	}
	r.PositionMs = 60_000
	seek, changed := ApplyReport(laptop, r, reportEpoch)
	if !changed || seek.Report != r || seek.Seq != laptop.Seq+1 {
		t.Fatalf("same second seek: %+v", seek)
	}
	r.AtMs, r.PositionMs = 101_000, 61_000
	progress, changed := ApplyReport(seek, r, reportEpoch)
	if !changed || progress.Report != r || progress.Seq != seek.Seq+1 || seek.PlaySeq != 2 || progress.PlaySeq != 2 {
		t.Fatalf("progress: %+v", progress)
	}
	if next, changed := ApplyReport(progress, seek.Report, reportEpoch); changed {
		t.Fatalf("out of order seek: %+v", next)
	}
	if next, changed := ApplyReport(progress, r, reportEpoch); changed || next.Seq != progress.Seq {
		t.Fatalf("redelivery: %+v", next)
	}
	stopped, changed := ApplyReport(progress, ownerReport("laptop", "b", "stopped", 101_000), reportEpoch)
	if !changed || stopped.Playing || stopped.Seq != progress.Seq+1 {
		t.Fatalf("same second stop: %+v", stopped)
	}
	if next, changed := ApplyReport(stopped, r, reportEpoch); !changed || !next.Playing || next.Seq != stopped.Seq+1 || next.PlaySeq != 6 {
		t.Fatalf("same second resume: %+v", next)
	}
}

func TestOwnerReport_SameTrackAfterExpiryStartsNewPlay(t *testing.T) {
	r := ownerReport("phone", "a", "playing", 100_000)
	cur, _ := ApplyReport(Intent{}, r, reportEpoch)
	r.AtMs = 370_000
	next, accepted := ApplyReport(cur, r, reportEpoch)
	if !accepted || cur.PlaySeq != 1 || next.PlaySeq != 2 {
		t.Fatalf("restart at deadline: accepted=%v play=%d next=%d", accepted, cur.PlaySeq, next.PlaySeq)
	}
}

func TestOwnerReport_PrunesObsoleteTerminals(t *testing.T) {
	i, _ := ApplyReport(Intent{}, ownerReport("phone", "a", "stopped", 103_000), reportEpoch)
	i, _ = ApplyReport(i, ownerReport("phone", "a", "stopped", 104_000), reportEpoch)
	i, _ = ApplyReport(i, ownerReport("phone", "b", "paused", 105_000), reportEpoch)
	if len(i.Terminals) != 2 {
		t.Fatalf("terminal watermarks: %v", i.Terminals)
	}
	i, _ = ApplyReport(i, ownerReport("laptop", "c", "playing", 104_000), reportEpoch)
	if len(i.Terminals) != 1 || i.Report.Player != "laptop" {
		t.Fatalf("pruned watermarks: %+v", i)
	}
	older := ownerReport("phone", "b", "playing", 104_000)
	if _, changed := ApplyReport(i, older, reportEpoch); changed {
		t.Fatal("play slipped past its pause during prune")
	}
	older.AtMs = 105_000
	if next, changed := ApplyReport(i, older, reportEpoch); !changed || next.Report != older {
		t.Fatal("same-second play couldn't resume after pause")
	}
}

func TestOwnerReport_RejectsInvalidPlay(t *testing.T) {
	r := ownerReport("laptop", "a", "playing", 100_000)
	cur, _ := ApplyReport(Intent{}, r, reportEpoch)
	for _, bad := range []Report{
		{Player: r.Player, State: "stopped", AtMs: 101_000},
		{Player: r.Player, TrackID: "b", State: r.State},
		{Player: r.Player, TrackID: "b", State: r.State, AtMs: math.MaxInt64},
		{Player: r.Player, TrackID: "b", State: r.State, AtMs: 101_000, Rate: 1e-20, Track: r.Track},
	} {
		if next, changed := ApplyReport(cur, bad, reportEpoch); changed || next.Report != r {
			t.Fatalf("invalid report %+v: %+v", bad, next)
		}
	}
}

func TestClock_LateReportKeepsSourceDeadline(t *testing.T) {
	r := ownerReport("laptop", "a", "playing", 1_000_000)
	r.PositionMs, r.Rate = 200_000, 2
	cur, changed := ApplyReport(Intent{}, r, reportEpoch)
	if !changed || !cur.PlayingAt(1_049_999) || cur.PlayingAt(1_050_000) || cur.PlayingAt(1_100_000) {
		t.Fatalf("late report: %+v", cur)
	}
}

func TestClock_UsesReportAndRate(t *testing.T) {
	r := Report{AtMs: 1_000_000, PositionMs: 60_000, Rate: 2, Track: Track{DurationMs: 180_000}}
	if start, end, expires, ok := playClock(r); !ok || start != 970_000 || end != 1_060_000 || expires != 1_090_000 {
		t.Fatalf("known play clock: %d %d %d, ok=%v", start, end, expires, ok)
	}
	r.Track.DurationMs = 0
	if start, end, expires, ok := playClock(r); !ok || start != 970_000 || end != 0 || expires != 1_600_000 {
		t.Fatalf("quiet stream clock: %d %d %d, ok=%v", start, end, expires, ok)
	}
}

func TestClock_ClampsAndNormalizesAtIngestion(t *testing.T) {
	r := ownerReport("laptop", "a", "playing", 1_000_000)
	r.PositionMs = 250_000
	for _, rate := range []float64{0, -1, math.Inf(1), math.NaN()} {
		r.Rate = rate
		cur, changed := ApplyReport(Intent{}, r, reportEpoch)
		if !changed || cur.Report.Rate != 1 {
			t.Fatalf("rate %v: %+v", rate, cur)
		}
		if start, end, expires, ok := playClock(cur.Report); !ok || start != 760_000 || end != 1_000_000 || expires != 1_030_000 {
			t.Fatalf("clamped clock: %d %d %d, ok=%v", start, end, expires, ok)
		}
	}
}

func TestClock_RejectsOverflow(t *testing.T) {
	for _, r := range []Report{
		{AtMs: 1_000_000, PositionMs: 60_000, Rate: 1e-20},
		{AtMs: 1_000_000, Rate: 1e-20, Track: Track{DurationMs: 60_000}},
		{AtMs: math.MaxInt64 - 40_000, Rate: 1, Track: Track{DurationMs: 20_000}},
		{AtMs: math.MaxInt64 - 1},
	} {
		if start, end, expires, ok := playClock(r); ok {
			t.Fatalf("overflow clock: %+v, %d %d %d", r, start, end, expires)
		}
	}
}
