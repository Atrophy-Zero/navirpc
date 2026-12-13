package presence

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type publishAlarm struct {
	id, payload string
	seconds     int32
}

func capturePublishAlarms(h *cutoverRig) *[]publishAlarm {
	var alarms []publishAlarm
	h.ScheduleOnce = func(seconds int32, payload, id string) error {
		alarms = append(alarms, publishAlarm{id, payload, seconds})
		return nil
	}
	h.CancelSchedule = func(string) error { return nil }
	return &alarms
}

func TestPublishBudget_ExactWindowBoundary(t *testing.T) {
	r := OwnerRecord{AttemptMs: []int64{1_000, 2_000, 3_000, 4_000}}
	if got := r.budgetAt(update, 21_000); got != 21_001 {
		t.Fatalf("update opening: %d", got)
	}
	if got := r.budgetAt(remove, 21_000); got != 21_000 {
		t.Fatalf("clear opening: %d", got)
	}
}

func TestOwner_QuietWindowAndCooldownKeepClearReserve(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	r := savedOwner(t, h.store)
	r.AttemptMs = []int64{95_000, 97_000, 98_000, 100_000}
	r.RateUntilMs = 110_000
	o := h.owner()
	in := o.inputs("u")
	in.intent.Burst = skipBurst{Binding: r.Active.Identity, ChangeMs: h.now, UntilMs: 102_000}
	work := r.action(r.Active.Revision, in, h.now)
	if work.op != update || work.notBeforeMs != 115_001 {
		t.Fatalf("update gate: op=%s at=%d", work.op, work.notBeforeMs)
	}
	h.report("paused", "two")
	work = r.action(r.Active.Revision, o.inputs("u"), h.now)
	if work.op != remove || work.notBeforeMs != 110_000 {
		t.Fatalf("clear gate: op=%s at=%d", work.op, work.notBeforeMs)
	}
}

func TestOwner_ClearPrecedenceAtBudgetOpening(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.bind("b")
	h.report("playing", "two")
	h.wake()
	h.report("paused", "two")
	r := savedOwner(t, h.store)
	r.AttemptMs = []int64{100_000, 100_001, 100_002, 100_003, 100_004}
	h.now = 120_001
	o := h.owner()
	in := o.inputs("u")
	work, at, err := o.choose("u", &r, in, 120_000)
	if err != nil || work.op != "" || at != 120_001 {
		t.Fatalf("selection before opening: rev=%d op=%s at=%d err=%v", work.rev, work.op, at, err)
	}
	work, _, err = o.choose("u", &r, in, h.now)
	if err != nil || work.op != remove || work.rev != r.Active.Revision {
		t.Fatalf("clear precedence: rev=%d op=%s err=%v", work.rev, work.op, err)
	}
}

func TestOwner_LateWakeKeepsTheEarlierClearFirst(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.bind("b")
	h.report("playing", "two")
	h.wake()
	h.now = 101_000
	h.report("playing", "three")
	o := h.owner()
	o.ReadIntent = func(user string) (Intent, bool, error) {
		i, ok, err := h.intent(user)
		i.Burst = skipBurst{Binding: identify("b", "app"), ChangeMs: 101_000, UntilMs: 103_000}
		return i, ok, err
	}
	armed := int64(0)
	o.armPublishWake = func(_ string, at int64) error { armed = at; return nil }
	h.remote.outcome = func(c cardCall) (bool, error) {
		return false, &SessionError{Op: c.op, Kind: Throttled, WaitMs: 1_500}
	}
	requireSessionError(t, o.Wake("u"), Throttled)
	if err := o.Wake("u"); err != nil || armed != 102_500 || len(h.remote.history) != 3 {
		t.Fatalf("parked clear: alarm=%d sends=%d err=%v", armed, len(h.remote.history), err)
	}
	h.now = 103_100
	h.remote.outcome = nil
	if err := o.Wake("u"); err != nil {
		t.Fatal(err)
	}
	h.show("card-2", "two", "bearer-b")
	if len(h.remote.history) != 4 {
		t.Fatalf("late wake: sends=%d", len(h.remote.history))
	}
	if c := h.remote.history[3]; c.op != remove || c.handle != "card-1" {
		t.Fatalf("late wake: op=%s handle=%q", c.op, c.handle)
	}
	h.now = 121_001
	if err := o.Wake("u"); err != nil {
		t.Fatal(err)
	}
	h.show("card-2", "three", "bearer-b")
}

func TestOwner_LateWakeOrdersClearAgainstRenewalWait(t *testing.T) {
	for _, tc := range []struct {
		name        string
		renewAfter  int64
		validBearer bool
		wantOp      string
	}{
		{"later renewal", 103_000, false, remove},
		{"same opening", 102_500, false, update},
		{"usable old bearer", 103_000, true, update},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOwnerRig(t)
			h.firstCard()
			h.bind("b")
			h.report("playing", "two")
			h.wake()
			h.now = 101_000
			h.report("playing", "three")
			r := savedOwner(t, h.store)
			if !tc.validBearer {
				r.Active.Login.ExpiresAt = h.now / 1000
			}
			r.Active.RenewAfterMs = tc.renewAfter
			if err := h.store.SaveOwner("u", r); err != nil {
				t.Fatal(err)
			}
			o := h.owner()
			armed := int64(0)
			o.armPublishWake = func(_ string, at int64) error { armed = at; return nil }
			h.remote.outcome = func(c cardCall) (bool, error) {
				return false, &SessionError{Op: c.op, Kind: Throttled, WaitMs: 1_500}
			}
			requireSessionError(t, o.Wake("u"), Throttled)
			if err := o.Wake("u"); err != nil || armed != 102_500 || len(h.remote.history) != 3 {
				t.Fatalf("retirement deadline: at=%d sends=%d err=%v", armed, len(h.remote.history), err)
			}
			h.now = 103_100
			h.remote.outcome = nil
			if err := o.Wake("u"); err != nil {
				t.Fatal(err)
			}
			if len(h.remote.history) != 4 || h.remote.history[3].op != tc.wantOp {
				t.Fatalf("late wake: history=%v", h.remote.history)
			}
		})
	}
}

func TestOwner_ArtReadDelayDoesNotParkReadyWork(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	o := h.owner()
	o.readArt = func(string, Intent, uint64) (artSelection, error) {
		h.now++
		return artSelection{image: testLogo}, nil
	}
	o.armPublishWake = func(_ string, at int64) error {
		t.Fatalf("ready update armed for %d", at)
		return nil
	}
	if err := o.Wake("u"); err != nil {
		t.Fatal(err)
	}
	h.show("card-1", "two", "bearer-a")
	if h.enqueues != 0 || len(h.remote.history) != 2 {
		t.Fatalf("ready update: wakes=%d sends=%d", h.enqueues, len(h.remote.history))
	}
}

func TestCutover_BudgetAlarmAfterScan(t *testing.T) {
	h := newCutover(t)
	alarms := capturePublishAlarms(h)
	h.must(h.Start())
	h.drain()
	for _, name := range []string{"one", "two", "three", "four", "settled"} {
		h.advance(1)
		h.must(h.play("playing", name, name))
		h.drain()
	}
	h.show("card-1", "four")
	hint, found, err := h.loadPublishHint(publishHintPrefix + "u")
	if err != nil || !found || hint.DueMs != 121_501 || len(*alarms) != 1 || (*alarms)[0].seconds != 17 {
		t.Fatalf("budget hint: %+v alarms=%d err=%v", hint, len(*alarms), err)
	}
	h.now = time.UnixMilli(121_500)
	h.tick()
	h.show("card-1", "four")
	h.now = time.UnixMilli(122_500)
	a := (*alarms)[0]
	h.must(h.Tick(a.id, a.payload, false))
	h.drain()
	h.show("card-1", "settled")
	if len(h.remote.history) != 5 || len(*alarms) != 1 {
		t.Fatalf("budget recovery: sends=%d alarms=%d", len(h.remote.history), len(*alarms))
	}
}

func TestCutover_EarlyAlarmRearmsForExtendedBurst(t *testing.T) {
	h, _ := heldBurstRig(t)
	alarms := capturePublishAlarms(h)
	h.must(h.Execute(publishLane("u"), []byte("u")))
	h.advance(1)
	h.must(h.play("playing", "phone", "fourth"))
	h.drain()
	if len(*alarms) != 1 {
		t.Fatalf("extended burst registered %d alarms", len(*alarms))
	}
	h.advance(1)
	before := bytes.Clone(h.store.rows[OwnerPrefix+"u"])
	intent := bytes.Clone(h.store.rows[IntentPrefix+"u"])
	first := (*alarms)[0]
	h.must(h.Tick(first.id, first.payload, false))
	h.drain()
	h.show("card-1", "second")
	if len(*alarms) != 2 || (*alarms)[1].id == first.id || (*alarms)[1].seconds != 1 ||
		!bytes.Equal(before, h.store.rows[OwnerPrefix+"u"]) || !bytes.Equal(intent, h.store.rows[IntentPrefix+"u"]) {
		t.Fatalf("early wake: alarms=%+v sends=%d", *alarms, len(h.remote.history))
	}
	h.advance(1)
	last := (*alarms)[1]
	h.must(h.Tick(last.id, last.payload, false))
	h.drain()
	h.show("card-1", "fourth")
	if len(h.remote.history) != 3 {
		t.Fatalf("burst publishes: %d", len(h.remote.history))
	}
}

func TestCutover_OldAlarmDoesNotRemoveReplacement(t *testing.T) {
	h, _ := heldBurstRig(t)
	alarms := capturePublishAlarms(h)
	h.must(h.Execute(publishLane("u"), []byte("u")))
	first := (*alarms)[0]
	h.must(h.Tick(first.id, first.payload, false))
	cancelled := ""
	h.CancelSchedule = func(id string) error { cancelled = id; return nil }
	h.must(h.armPublishWake("u", h.scheduled, h.now.UnixMilli()+1_000))
	h.drain()
	hint, found, err := h.loadPublishHint(publishHintPrefix + "u")
	if err != nil || !found || len(*alarms) != 2 || cancelled != first.id || hint.ID != (*alarms)[1].id {
		t.Fatalf("replacement: old=%s hint=%+v alarms=%d err=%v", cancelled, hint, len(*alarms), err)
	}
	h.show("card-1", "second")
}

func TestCutover_CancelledAlarmDoesNotLeaveHint(t *testing.T) {
	for _, due := range []bool{false, true} {
		name := "replacement refused"
		if due {
			name = "deadline passed"
		}
		t.Run(name, func(t *testing.T) {
			h, _ := heldBurstRig(t)
			alarms := capturePublishAlarms(h)
			h.must(h.Execute(publishLane("u"), []byte("u")))
			at := h.now.UnixMilli() + 1_000
			refused := errors.New("replacement refused")
			h.ScheduleOnce = func(int32, string, string) error { return refused }
			h.CancelSchedule = func(id string) error {
				if id != (*alarms)[0].id {
					t.Fatalf("wrong cancellation: %s", id)
				}
				if due {
					h.advance(1)
				}
				return nil
			}
			err := h.armPublishWake("u", h.scheduled, at)
			if due && err != nil || !due && !errors.Is(err, refused) {
				t.Fatalf("replacement outcome: %v", err)
			}
			if _, found, err := h.loadPublishHint(publishHintPrefix + "u"); err != nil || found {
				t.Fatalf("cancelled hint: present=%v err=%v", found, err)
			}
			if due && len(h.pending) != 1 {
				t.Fatalf("due wake: %v", h.pending)
			}
		})
	}
}

func TestCutover_RefusedAlarmLeavesScanRecovery(t *testing.T) {
	h, _ := heldBurstRig(t)
	refused := errors.New("alarm refused")
	h.ScheduleOnce = func(int32, string, string) error { return refused }
	h.CancelSchedule = func(string) error { t.Error("cancelled a refused alarm"); return nil }
	if err := h.Execute(publishLane("u"), []byte("u")); !errors.Is(err, refused) {
		t.Fatalf("alarm failure: %v", err)
	}
	h.show("card-1", "second")
	h.advance(2)
	h.tick()
	h.show("card-1", "third")
}

func TestCutover_AlarmCannotReplayStoppedOrOldLoad(t *testing.T) {
	for _, reload := range []bool{false, true} {
		name := "pause"
		if reload {
			name = "reload"
		}
		t.Run(name, func(t *testing.T) {
			h, _ := heldBurstRig(t)
			alarms := capturePublishAlarms(h)
			h.must(h.Execute(publishLane("u"), []byte("u")))
			first := (*alarms)[0]
			h.must(h.Tick(first.id, first.payload, false))
			if reload {
				h.must(h.Start())
			} else {
				h.must(h.play("paused", "phone", "third"))
			}
			h.advance(3)
			h.drain()
			if len(h.remote.history) != 3 || h.remote.history[2].op != remove || len(h.remote.visible) != 0 {
				t.Fatalf("alarm after %s: sends=%d visible=%d", name, len(h.remote.history), len(h.remote.visible))
			}
		})
	}
}

func TestOwner_FailedRetireeRenewalDoesNotLoseActiveDeadline(t *testing.T) {
	for _, failedSave := range []bool{false, true} {
		name := "saved"
		if failedSave {
			name = "write refused"
		}
		t.Run(name, func(t *testing.T) {
			h := newOwnerRig(t)
			h.firstCard()
			h.bind("b")
			h.report("playing", "two")
			h.wake()
			h.now = 3_701_000
			h.report("playing", "three")
			i, _, err := h.intent("u")
			if err != nil {
				t.Fatal(err)
			}
			i.Burst = skipBurst{Binding: identify("b", "app"), ChangeMs: h.now, UntilMs: 3_703_000}
			b, err := json.Marshal(i)
			if err != nil {
				t.Fatal(err)
			}
			h.store.rows[IntentPrefix+"u"] = b
			h.enqueues = 0
			timeout := errors.New("renewal timed out")
			h.refresh = func(_, _ string) (string, string, int64, error) {
				if failedSave {
					h.store.failSave = h.store.writes + 1
				}
				return "", "", 0, timeout
			}
			o := h.owner()
			armed := int64(0)
			o.armPublishWake = func(_ string, at int64) error { armed = at; return nil }
			if err := o.Wake("u"); !errors.Is(err, timeout) || len(h.remote.history) != 2 {
				t.Fatalf("retiree renewal: sends=%d err=%v", len(h.remote.history), err)
			}
			if failedSave {
				if h.enqueues != 0 || armed != 0 {
					t.Fatal("write refusal continued publisher work")
				}
				return
			}
			if h.enqueues != 1 {
				t.Fatalf("retiree continuation: %d", h.enqueues)
			}
			if err := o.Wake("u"); err != nil || armed != 3_703_000 {
				t.Fatalf("active deadline: alarm=%d err=%v", armed, err)
			}
		})
	}
}

func TestOwner_ParkedRetirementSendLeavesActiveWake(t *testing.T) {
	for _, failedSave := range []bool{false, true} {
		name := "saved"
		if failedSave {
			name = "write refused"
		}
		t.Run(name, func(t *testing.T) {
			h := newOwnerRig(t)
			h.firstCard()
			h.bind("b")
			h.report("playing", "two")
			h.wake()
			r := savedOwner(t, h.store)
			r.AttemptMs = []int64{98_000, 99_000, 100_000}
			if err := h.store.SaveOwner("u", r); err != nil {
				t.Fatal(err)
			}
			h.enqueues = 0
			h.report("playing", "settled")
			timeout := errors.New("retirement clear timed out")
			h.remote.outcome = func(c cardCall) (bool, error) {
				if c.op != remove || c.handle != "card-1" {
					t.Fatalf("retirement chose %+v", c)
				}
				if failedSave {
					h.store.failSave = h.store.writes + 1
				}
				return false, timeout
			}
			o := h.owner()
			var armed int64
			o.armPublishWake = func(_ string, at int64) error { armed = at; return nil }
			if err := o.Wake("u"); !errors.Is(err, timeout) || len(h.remote.history) != 3 {
				t.Fatalf("retirement: sends=%d err=%v", len(h.remote.history), err)
			}
			if failedSave {
				if h.enqueues != 0 {
					t.Fatal("failed result save continued publisher work")
				}
				return
			}
			if h.enqueues != 1 {
				t.Fatalf("retirement continuation: %d", h.enqueues)
			}
			if err := o.Wake("u"); err != nil || armed != 118_001 || len(h.remote.history) != 3 {
				t.Fatalf("active deadline: at=%d sends=%d err=%v", armed, len(h.remote.history), err)
			}
		})
	}
}
