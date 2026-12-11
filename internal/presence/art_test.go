package presence

import (
	"testing"
	"time"
)

func TestLateArt_PauseWins(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	w := ArtWorker{
		Epoch: h.load.Epoch, Now: func() time.Time { return time.UnixMilli(h.now) },
		ReadCurrent: func(user string) (Intent, string, error) {
			intent, _, err := h.intent(user)
			return intent, "itunes", err
		},
		ReadMemo: func(string) (ArtMemo, bool, error) { return ArtMemo{}, false, nil },
		Resolve: func(ArtPlay) (string, error) {
			h.now += 1000
			h.report("paused", "one")
			h.wake()
			return "https://example.test/one", nil
		},
		SaveMemo: func(string, ArtMemo, int64) error {
			t.Fatal("late lookup saved a memo after pause")
			return nil
		},
		Enqueue: func(string) error {
			t.Fatal("late lookup woke the publisher")
			return nil
		},
	}
	if err := w.Wake("u"); err != nil || len(h.remote.visible) != 0 || len(h.remote.history) != 2 {
		t.Fatalf("pause during lookup: err=%v visible=%d calls=%d", err, len(h.remote.visible), len(h.remote.history))
	}
}

func TestArtWorker_ReusesCurrentTrackMemo(t *testing.T) {
	r := ownerReport("phone", "one", "playing", 100_000)
	r.PositionMs = 239_000
	intent, _ := ApplyReport(Intent{}, r, reportEpoch)
	now, policy := int64(130_500), "itunes"
	var memo ArtMemo
	var ttl int64
	var resolves, wakes int
	w := ArtWorker{
		Epoch: reportEpoch, Now: func() time.Time { return time.UnixMilli(now) },
		ReadCurrent: func(string) (Intent, string, error) { return intent, policy, nil },
		ReadMemo:    func(string) (ArtMemo, bool, error) { return memo, memo.UntilMs != 0, nil },
		Resolve: func(ArtPlay) (string, error) {
			resolves++
			return "https://example.test/one", nil
		},
		SaveMemo: func(_ string, result ArtMemo, seconds int64) error {
			memo, ttl = result, seconds
			return nil
		},
		Enqueue: func(string) error { wakes++; return nil },
	}
	if err := w.Wake("u"); err != nil {
		t.Fatal(err)
	}
	r.AtMs, r.PositionMs = 101_000, 239_500
	intent, _ = ApplyReport(intent, r, reportEpoch)
	if err := w.Wake("u"); err != nil {
		t.Fatal(err)
	}
	play, _ := CurrentArtPlay(intent, reportEpoch, policy, now)
	if image, ok := memo.ImageFor(play, now); !ok || image != "https://example.test/one" ||
		resolves != 1 || wakes != 1 || ttl != 1 || memo.UntilMs != 131_000 {
		t.Fatalf("memo: hit=%v lookups=%d wakes=%d ttl=%d until=%d", ok, resolves, wakes, ttl, memo.UntilMs)
	}
	if _, ok := memo.ImageFor(play, 131_000); ok {
		t.Fatal("rounded storage TTL extended the memo")
	}
}

func TestArtMemo_RequiresCurrentTrackEpochAndPolicy(t *testing.T) {
	intent, _ := ApplyReport(Intent{}, ownerReport("phone", "one", "playing", 100_000), reportEpoch)
	play, _ := CurrentArtPlay(intent, reportEpoch, "itunes", 101_000)
	memo := ArtMemo{Key: play.Key, UntilMs: 370_000}
	if image, ok := memo.ImageFor(play, 101_000); !ok || image != "" {
		t.Fatal("empty lookup result became a cache miss")
	}
	for _, key := range []ArtKey{
		{Epoch: reportEpoch, TrackID: "two", Policy: "itunes"},
		{Epoch: "new-load", TrackID: "one", Policy: "itunes"},
		{Epoch: reportEpoch, TrackID: "one", Policy: "caa"},
	} {
		play.Key = key
		if _, ok := memo.ImageFor(play, 101_000); ok {
			t.Fatalf("old result matched %+v", key)
		}
	}
	if _, ok := CurrentArtPlay(intent, reportEpoch, "", 101_000); ok {
		t.Fatal("disabled art selected a play")
	}
}
