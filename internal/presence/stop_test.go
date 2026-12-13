package presence

import (
	"errors"
	"testing"
	"time"

	"atrophy/navirpc/internal/auth"
)

type stopAlarm struct {
	id, payload string
	count       int
}

func activeStopRig(t *testing.T) (*cutoverRig, *stopAlarm) {
	t.Helper()
	h := newCutover(t)
	alarm := new(stopAlarm)
	h.ScheduleOnce = func(seconds int32, payload, id string) error {
		if seconds != 1 {
			t.Fatalf("stop delay: %d", seconds)
		}
		alarm.count++
		alarm.id, alarm.payload = id, payload
		return nil
	}
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.must(h.play("playing", "phone", "first"))
	h.drain()
	h.show("card-1", "first")
	return h, alarm
}

func TestCutover_StopThenNextTrackUpdatesHandle(t *testing.T) {
	h, alarm := activeStopRig(t)
	h.must(h.play("stopped", "phone", "first"))
	h.drain()
	h.show("card-1", "first")
	i := h.intentRecord()
	if i.Playing || i.StopUntilMs != h.now.UnixMilli()+1000 || len(h.remote.history) != 1 || alarm.count != 1 {
		t.Fatalf("held stop: playing=%v until=%d requests=%d alarms=%d", i.Playing, i.StopUntilMs, len(h.remote.history), alarm.count)
	}
	h.art.Fallback = testLogo
	h.must(h.Execute(publishLane("u"), []byte("u")))
	if len(h.remote.history) != 1 {
		t.Fatalf("restyled during stop hold: %d requests", len(h.remote.history))
	}

	h.now = h.now.Add(300 * time.Millisecond)
	h.must(h.play("starting", "phone", "second"))
	h.drain()
	h.show("card-1", "second")
	h.advance(1)
	h.must(h.Tick(alarm.id, alarm.payload, false))
	h.drain()
	if len(h.remote.history) != 2 || h.remote.history[1].op != update || h.intentRecord().StopUntilMs != 0 {
		t.Fatalf("skip after wake: requests=%d until=%d", len(h.remote.history), h.intentRecord().StopUntilMs)
	}
}

func TestCutover_StopClearsOnDeadline(t *testing.T) {
	h, alarm := activeStopRig(t)
	h.must(h.play("stopped", "phone", "first"))
	h.drain()
	h.show("card-1", "first")
	h.advance(1)
	h.must(h.Tick(alarm.id, alarm.payload, false))
	h.drain()
	if len(h.remote.visible) != 0 || len(h.remote.history) != 2 || h.remote.history[1].op != remove {
		t.Fatalf("stopped at deadline: visible=%d requests=%d", len(h.remote.visible), len(h.remote.history))
	}
}

func TestCutover_PauseAndRevocationBypassStopGrace(t *testing.T) {
	for _, cause := range []string{"pause", "grant revoked"} {
		t.Run(cause, func(t *testing.T) {
			h, _ := activeStopRig(t)
			h.must(h.play("stopped", "phone", "first"))
			h.drain()
			if cause == "pause" {
				h.must(h.play("paused", "phone", "first"))
			} else {
				h.granted = false
				h.must(h.Execute(publishLane("u"), []byte("u")))
			}
			h.drain()
			if len(h.remote.visible) != 0 || len(h.remote.history) != 2 || h.remote.history[1].op != remove {
				t.Fatalf("forced clear during grace: visible=%d requests=%d", len(h.remote.visible), len(h.remote.history))
			}
		})
	}
}

func TestCutover_OneShotFailureClearsWithoutGrace(t *testing.T) {
	h, _ := activeStopRig(t)
	schedulerErr := errors.New("test one-shot failed")
	h.ScheduleOnce = func(int32, string, string) error { return schedulerErr }
	if err := h.play("stopped", "phone", "first"); !errors.Is(err, schedulerErr) {
		t.Fatalf("scheduler failure: %v", err)
	}
	h.drain()
	if len(h.remote.visible) != 0 || len(h.remote.history) != 2 || h.remote.history[1].op != remove || h.intentRecord().StopUntilMs != 0 {
		t.Fatalf("failed schedule held card: visible=%d requests=%d until=%d",
			len(h.remote.visible), len(h.remote.history), h.intentRecord().StopUntilMs)
	}
}

func TestCutover_StopWithoutTimeForGraceClears(t *testing.T) {
	for _, cause := range []string{"slow report", "play about to expire"} {
		t.Run(cause, func(t *testing.T) {
			h, alarm := activeStopRig(t)
			if cause == "slow report" {
				read := h.ReadBindings
				h.ReadBindings = func() (auth.Bindings, error) {
					h.ReadBindings = read
					h.now = h.now.Add(750 * time.Millisecond)
					return read()
				}
			} else {
				h.advance(59)
			}
			h.must(h.play("stopped", "phone", "first"))
			h.drain()
			if alarm.count != 0 || len(h.remote.visible) != 0 || h.intentRecord().StopUntilMs != 0 {
				t.Fatalf("stop without grace: alarms=%d visible=%d until=%d", alarm.count, len(h.remote.visible), h.intentRecord().StopUntilMs)
			}
		})
	}
}

func TestCutover_LateStopRegistrationDoesNotHold(t *testing.T) {
	for _, cause := range []string{"half the grace spent", "play expires before alarm"} {
		t.Run(cause, func(t *testing.T) {
			h, alarm := activeStopRig(t)
			delay := 750 * time.Millisecond
			if cause == "play expires before alarm" {
				h.advance(58)
				h.now = h.now.Add(250 * time.Millisecond)
				delay = 400 * time.Millisecond
			}
			schedule := h.ScheduleOnce
			h.ScheduleOnce = func(seconds int32, payload, id string) error {
				h.now = h.now.Add(delay)
				return schedule(seconds, payload, id)
			}
			h.must(h.play("stopped", "phone", "first"))
			h.drain()
			if alarm.count != 1 || h.intentRecord().StopUntilMs != 0 || len(h.remote.visible) != 0 {
				t.Fatalf("late stop alarm: count=%d hold=%d visible=%d", alarm.count, h.intentRecord().StopUntilMs, len(h.remote.visible))
			}
			h.advance(1)
			h.must(h.Tick(alarm.id, alarm.payload, false))
			h.drain()
			if len(h.remote.history) != 2 || h.remote.history[1].op != remove {
				t.Fatalf("late wake: %+v", h.remote.history)
			}
		})
	}
}
