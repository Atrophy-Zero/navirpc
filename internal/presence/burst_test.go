package presence

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestCutover_SkipBurstKeepsLatestTrack(t *testing.T) {
	h, _ := activeStopRig(t)
	h.advance(1)
	h.must(h.play("playing", "phone", "second"))
	h.drain()
	h.show("card-1", "second")
	for _, title := range []string{"third", "fourth", "fifth"} {
		h.advance(1)
		h.must(h.play("playing", "phone", title))
		h.drain()
		h.show("card-1", "second")
	}
	h.advance(1)
	r := cutoverReport("playing", "phone", "fifth")
	r.PositionMs = 1_000
	h.must(h.PlaybackReport("u", h.now.Unix(), r))
	h.drain()
	h.show("card-1", "second")
	h.advance(1)
	h.must(h.Execute(publishLane("u"), []byte("u")))
	h.show("card-1", "fifth")
	if len(h.remote.history) != 3 || h.remote.history[2].op != update {
		t.Fatalf("burst publishes: %d", len(h.remote.history))
	}
}

func TestCutover_SkipBurstCarriesAcrossStopGrace(t *testing.T) {
	for _, grace := range []bool{true, false} {
		name := "within grace"
		if !grace {
			name = "after grace"
		}
		t.Run(name, func(t *testing.T) {
			h, alarm := activeStopRig(t)
			h.advance(1)
			h.must(h.play("starting", "phone", "second"))
			h.drain()
			h.must(h.play("stopped", "phone", "second"))
			h.drain()
			if grace {
				h.now = h.now.Add(300 * time.Millisecond)
			} else {
				h.advance(1)
				h.must(h.Tick(alarm.id, alarm.payload, false))
				h.drain()
			}
			h.must(h.play("starting", "phone", "third"))
			h.drain()
			if grace {
				h.show("card-1", "second")
				if h.intentRecord().Burst.UntilMs != 104_800 {
					t.Fatalf("same-second skip: %+v", h.intentRecord().Burst)
				}
			} else {
				h.show("card-4", "third")
				if h.intentRecord().Burst != (skipBurst{}) {
					t.Fatal("expired stop carried the burst")
				}
			}
		})
	}
}

func TestCutover_PauseAndTakeoverBypassSkipBurst(t *testing.T) {
	for _, action := range []string{"pause", "takeover", "expiry", "revoke"} {
		t.Run(action, func(t *testing.T) {
			h, _ := heldBurstRig(t)
			switch action {
			case "pause":
				h.must(h.play("paused", "phone", "third"))
			case "takeover":
				h.must(h.play("playing", "desktop", "other"))
			case "expiry":
				h.must(h.play("expired", "phone", "third"))
			case "revoke":
				h.granted = false
				h.must(h.Execute(publishLane("u"), []byte("u")))
			}
			h.drain()
			if action == "takeover" {
				h.show("card-1", "other")
			} else if len(h.remote.visible) != 0 || h.remote.history[2].op != remove {
				t.Fatal("burst blocked clear")
			}
			if action != "revoke" && h.intentRecord().Burst != (skipBurst{}) {
				t.Fatalf("burst after %s: %+v", action, h.intentRecord().Burst)
			}
		})
	}
}

func TestOwner_SkipDuringReservationRollsBackAttempt(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	o := h.owner()
	r := savedOwner(t, h.store)
	candidate, _, err := o.workFor("u", &r, r.Active.Revision, o.inputs("u"), h.now)
	if err != nil || !candidate.ready() {
		t.Fatalf("leading update: ready=%v err=%v", candidate.ready(), err)
	}
	read := o.ReadLoad
	writes := h.store.writes
	injected := false
	o.ReadLoad = func() (LoadState, bool, error) {
		if h.store.writes == writes+1 && !injected {
			injected = true
			var cur Intent
			if err := json.Unmarshal(h.store.rows[IntentPrefix+"u"], &cur); err != nil {
				t.Fatal(err)
			}
			binding := identify("a", "app")
			cur.Burst = skipBurst{Binding: binding, ChangeMs: h.now}
			h.now++
			h.report("playing", "three")
			next, _, err := h.intent("u")
			if err != nil {
				t.Fatal(err)
			}
			applySkipBurst(cur, &next, binding, h.now)
			raw, err := json.Marshal(next)
			if err != nil {
				t.Fatal(err)
			}
			h.store.rows[IntentPrefix+"u"] = raw
		}
		return read()
	}
	err = o.Wake("u")
	r = savedOwner(t, h.store)
	if err != nil || !injected || len(h.remote.history) != 1 || r.Active.Pending != "" || len(r.AttemptMs) != 1 {
		t.Fatalf("burst reservation: injected=%v pending=%q attempts=%d sends=%d err=%v", injected, r.Active.Pending, len(r.AttemptMs), len(h.remote.history), err)
	}
	blocked, err := o.checkedWork("u", &r, candidate)
	if err != nil || blocked.op != update || blocked.notBeforeMs != 102_001 {
		t.Fatalf("pre-send hold: op=%s until=%d err=%v", blocked.op, blocked.notBeforeMs, err)
	}
}

func TestIntent_ReadsOldRowsAndBurstRows(t *testing.T) {
	const key = IntentPrefix + "u"
	h, _ := heldBurstRig(t)
	store := runtimeStore{h.KV}
	live := h.intentRecord()
	if live.Burst.UntilMs != 105_500 {
		t.Fatalf("saved burst: %+v", live.Burst)
	}
	const old = `{"Epoch":"older","Seq":1,"Playing":true,"Report":{"Player":"phone","TrackID":"a","State":"playing","Track":{"Title":"a","Artist":"b","AlbumArtist":"","Album":"c","RGID":"","AlbumID":"","DurationMs":30000},"AtMs":1000,"PositionMs":0,"Rate":1},"Displaced":null}`
	h.must(h.store.Set(key, []byte(old)))
	got, ok, err := store.intent("u")
	if err != nil || !ok || !got.Playing || got.Burst != (skipBurst{}) || !bytes.Equal(h.store.rows[key], []byte(old)) {
		t.Fatalf("old intent: present=%v burst=%+v err=%v", ok, got.Burst, err)
	}
}

func heldBurstRig(t *testing.T) (*cutoverRig, *stopAlarm) {
	t.Helper()
	h, alarm := activeStopRig(t)
	for _, next := range []string{"second", "third"} {
		h.advance(1)
		h.must(h.play("starting", "phone", next))
		h.drain()
	}
	h.show("card-1", "second")
	return h, alarm
}
