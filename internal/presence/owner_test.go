package presence

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"atrophy/navirpc/internal/auth"
)

type cardCall struct {
	op, bearer, handle string
	card               Activity
}

type remoteCards struct {
	history      []cardCall
	visible      map[string]cardCall
	outcome      func(cardCall) (apply bool, err error)
	updateHandle string
}

func (r *remoteCards) Publish(_ string, d Desired, handle string, creds Creds) (string, error) {
	op := update
	if handle == "" {
		op, handle = create, fmt.Sprintf("card-%d", len(r.history)+1)
	}
	c := cardCall{op: op, bearer: creds.Access, handle: handle, card: d.Act}
	apply, err := r.call(c)
	if apply {
		if op == update && r.updateHandle != "" {
			delete(r.visible, handle)
			handle = r.updateHandle
		}
		r.visible[handle] = c
	}
	return handle, err
}

func (r *remoteCards) Clear(_, handle string, creds Creds) error {
	apply, err := r.call(cardCall{op: remove, bearer: creds.Access, handle: handle})
	if apply {
		delete(r.visible, handle)
	}
	return err
}

func (r *remoteCards) call(c cardCall) (bool, error) {
	r.history = append(r.history, c)
	if r.outcome != nil {
		return r.outcome(c)
	}
	return true, nil
}

type refreshFunc func(app, refresh string) (string, string, int64, error)

func (f refreshFunc) Refresh(app, refresh string) (string, string, int64, error) {
	return f(app, refresh)
}

type ownerRig struct {
	t          *testing.T
	store      *memoryOwnerStore
	remote     *remoteCards
	now        int64
	load       LoadState
	bindings   auth.Bindings
	bindingErr error
	grant      bool
	grantErr   error
	refresh    refreshFunc
	enqueues   int
}

func newOwnerRig(t *testing.T) *ownerRig {
	t.Helper()
	h := &ownerRig{
		t: t, now: 100_000,
		store:  &memoryOwnerStore{rows: make(map[string]json.RawMessage)},
		remote: &remoteCards{visible: make(map[string]cardCall)},
		load:   LoadState{Version: OwnerVersion, Epoch: "one", StartedMs: 90_000, Ready: true},
		grant:  true,
		refresh: func(_, token string) (string, string, int64, error) {
			return "bearer-" + token, "rotated-" + token, 7200, nil
		},
	}
	h.bind("a")
	return h
}

func (h *ownerRig) bind(seed string) {
	h.bindings = auth.Bindings{
		Active:  map[string]auth.Binding{"u": {Seed: seed, ClientID: "app"}},
		Members: map[string]bool{"u": true}, Complete: true,
	}
}

func (h *ownerRig) intent(_ string) (Intent, bool, error) {
	var i Intent
	b, ok := h.store.rows[IntentPrefix+"u"]
	if !ok {
		return i, false, nil
	}
	err := json.Unmarshal(b, &i)
	return i, err == nil, err
}

func (h *ownerRig) report(state, title string) {
	h.t.Helper()
	i, _, err := h.intent("u")
	if err != nil {
		h.t.Fatal(err)
	}
	r := Report{
		Player: "p", TrackID: title, State: state, AtMs: h.now,
		Track: Track{Title: title, Artist: "Artist", DurationMs: 3_600_000},
	}
	next, save := ApplyReport(i, r, h.load.Epoch)
	if !save {
		h.t.Fatalf("report ignored: %s %s", state, title)
	}
	b, err := json.Marshal(next)
	if err != nil {
		h.t.Fatal(err)
	}
	h.store.rows[IntentPrefix+"u"] = b
}

func (h *ownerRig) owner() *Owner {
	return &Owner{
		Store: h.store, Now: func() time.Time { return time.UnixMilli(h.now) }, Epoch: h.load.Epoch,
		ReadLoad:     func() (LoadState, bool, error) { return h.load, true, nil },
		ReadIntent:   h.intent,
		ReadBindings: func() (auth.Bindings, error) { return h.bindings, h.bindingErr },
		HasGrant:     func(string) (bool, error) { return h.grant, h.grantErr },
		Refresh:      h.refresh, Publisher: h.remote,
		Enqueue: func(string) error { h.enqueues++; return nil },
	}
}

func (h *ownerRig) wake() {
	h.t.Helper()
	if err := h.owner().Wake("u"); err != nil {
		h.t.Fatal(err)
	}
}

func (h *ownerRig) show(handle, title, bearer string) {
	h.t.Helper()
	c, ok := h.remote.visible[handle]
	if !ok || c.card.Details != title || c.bearer != bearer {
		h.t.Fatalf("visible card %q: present=%v title=%q account=%q", handle, ok, c.card.Details, c.bearer)
	}
}

func (h *ownerRig) firstCard() {
	h.t.Helper()
	h.report("playing", "one")
	h.wake()
	h.show("card-1", "one", "bearer-a")
}

func requireSessionError(t *testing.T, err error, kind SessionFailure) {
	t.Helper()
	e, ok := errors.AsType[*SessionError](err)
	if !ok || e.Kind != kind {
		t.Fatalf("session error: %v", err)
	}
}

func TestOwner_RefusedCreateUsesLatestPlay(t *testing.T) {
	h := newOwnerRig(t)
	h.report("playing", "one")
	h.remote.outcome = func(cardCall) (bool, error) { return false, &SessionError{Op: create, Kind: NotSent} }
	requireSessionError(t, h.owner().Wake("u"), NotSent)
	h.report("playing", "two")
	h.wake()
	h.now += 5000
	h.remote.outcome = nil
	h.wake()
	h.show("card-2", "two", "bearer-a")
	r := savedOwner(t, h.store)
	if len(h.remote.history) != 2 || len(r.AttemptMs) != 2 || r.Active.Revision != 1 || r.Active.Pending != "" {
		t.Fatal("retry missed the refusal wait or changed revision")
	}
}

func TestOwner_LostCreateHoldsAcrossRestart(t *testing.T) {
	h := newOwnerRig(t)
	h.report("playing", "one")
	h.remote.outcome = func(cardCall) (bool, error) {
		return true, &SessionError{Op: create, Kind: Uncertain}
	}
	first, restarted := h.owner(), h.owner()
	err := first.Wake("u")
	requireSessionError(t, err, Uncertain)
	if !strings.Contains(err.Error(), "held and won't retry") {
		t.Fatalf("missing initial hold diagnostic: %v", err)
	}
	h.remote.outcome = nil
	h.now += 86_400_000
	h.report("playing", "two")
	if err := restarted.Wake("u"); err != nil {
		t.Fatal(err)
	}
	r := savedOwner(t, h.store)
	h.show("card-1", "one", "bearer-a")
	if len(h.remote.history) != 1 || r.Active.Pending != create || !r.Active.HoldReported {
		t.Fatal("time or restart let a second create through")
	}
}

func TestOwner_CreateWriteBarriers(t *testing.T) {
	for _, stage := range []string{"reservation", "result"} {
		t.Run(stage, func(t *testing.T) {
			h := newOwnerRig(t)
			h.refresh = func(_, token string) (string, string, int64, error) {
				delta := 2
				if stage == "reservation" {
					delta = 1
				}
				h.store.failSave = h.store.writes + 1 + delta
				return "bearer-a", "rotated-" + token, 7200, nil
			}
			h.report("playing", "one")
			first, restarted := h.owner(), h.owner()
			if err := first.Wake("u"); !errors.Is(err, errStore) {
				t.Fatalf("write fault: %v", err)
			}
			r := savedOwner(t, h.store)
			if r.Active.Revision != 1 || r.Active.Login.Refresh != "rotated-a" {
				t.Fatal("session write lost saved rotation")
			}
			if stage == "reservation" {
				if len(h.remote.visible) != 0 || len(h.remote.history) != 0 || r.Active.Pending != "" {
					t.Fatal("sent without saving the reservation")
				}
				if err := restarted.Wake("u"); err != nil {
					t.Fatal(err)
				}
				h.show("card-1", "one", "bearer-a")
				return
			}
			h.show("card-1", "one", "bearer-a")
			h.now += 86_400_000
			h.report("playing", "two")
			if err := restarted.Wake("u"); err == nil || !strings.Contains(err.Error(), "held and won't retry") {
				t.Fatalf("missing recovered hold diagnostic: %v", err)
			}
			h.wake()
			if len(h.remote.history) != 1 || r.Active.Pending != create || r.Active.Handle != "" {
				t.Fatal("lost result failed to hold the revision indefinitely")
			}
		})
	}
}

func TestOwner_UnknownUpdateAndDeleteFenceHandle(t *testing.T) {
	for _, op := range []string{update, remove} {
		t.Run(op, func(t *testing.T) {
			h := newOwnerRig(t)
			h.firstCard()
			h.now = 105_000
			if op == remove {
				h.report("paused", "one")
			} else {
				h.report("playing", "two")
			}
			h.remote.outcome = func(cardCall) (bool, error) { return false, &SessionError{Op: op, Kind: Uncertain} }
			first, restarted := h.owner(), h.owner()
			requireSessionError(t, first.Wake("u"), Uncertain)
			h.show("card-1", "one", "bearer-a")
			// the old request can land after we stopped waiting for it
			if op == remove {
				delete(h.remote.visible, "card-1")
			} else {
				h.remote.visible["card-1"] = h.remote.history[1]
				h.show("card-1", "two", "bearer-a")
			}
			h.now, h.remote.outcome = 86_505_000, nil
			h.report("starting", "three")
			if err := restarted.Wake("u"); err != nil {
				t.Fatal(err)
			}
			s := savedOwner(t, h.store).Active
			if len(h.remote.history) != 2 || s.Handle != "card-1" || s.Pending != op {
				t.Fatal("time or restart let a follow-up run through an uncertain handle")
			}
		})
	}
}

func TestOwner_ClearsReplacementHandleAfterReload(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.remote.updateHandle = "replacement"
	h.report("playing", "two")
	h.wake()
	h.show("replacement", "two", "bearer-a")

	h.load.Epoch = "two"
	h.wake()
	if len(h.remote.history) != 3 || len(h.remote.visible) != 0 ||
		h.remote.history[2].op != remove || h.remote.history[2].handle != "replacement" {
		t.Fatal("new owner didn't clear the handle returned by update")
	}
}

func TestOwner_RejectedBearerDoesNotComeBack(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	h.remote.outcome = func(c cardCall) (bool, error) { return false, &SessionError{Op: c.op, Kind: BearerRejected} }
	first, restarted := h.owner(), h.owner()
	requireSessionError(t, first.Wake("u"), BearerRejected)
	requireSessionError(t, restarted.Wake("u"), BearerRejected)
	h.wake()
	r := savedOwner(t, h.store)
	h.show("card-1", "one", "bearer-a")
	if len(h.remote.history) != 3 || h.remote.history[2].bearer != "bearer-rotated-a" ||
		r.Active.Login.Access != "" || r.Active.Login.Dead || r.Active.WaitUntilMs != 105_000 {
		t.Fatal("401 loop used a rejected bearer or killed the grant")
	}
	h.now += 5000
	h.refresh = func(_, _ string) (string, string, int64, error) { return "bearer-a", "new-rotation", 7200, nil }
	if err := h.owner().Wake("u"); err == nil || len(h.remote.history) != 3 ||
		savedOwner(t, h.store).Active.Login.Refresh != "new-rotation" {
		t.Fatal("reissued rejected bearer reached the wire or lost the new rotation")
	}
}

func TestOwner_RejectedUpdateDoesNotBlockPause(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	h.remote.outcome = func(c cardCall) (bool, error) {
		if c.op == remove {
			return true, nil
		}
		return false, &SessionError{Op: c.op, Kind: CardRejected}
	}
	requireSessionError(t, h.owner().Wake("u"), CardRejected)
	h.wake()
	h.report("paused", "two")
	h.wake()
	if len(h.remote.history) != 3 || h.remote.history[2].op != remove ||
		len(h.remote.visible) != 0 || savedOwner(t, h.store).Active.Handle != "" {
		t.Fatal("rejected card was retried or its predecessor survived pause")
	}
}

func TestOwner_RebindPublishesWithoutOldCleanup(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.bind("b")
	h.report("playing", "two")
	h.remote.outcome = func(c cardCall) (bool, error) {
		if c.op == remove {
			return false, &SessionError{Op: c.op, Kind: Unclassified}
		}
		return true, nil
	}
	h.wake()
	h.show("card-2", "two", "bearer-b")
	requireSessionError(t, h.owner().Wake("u"), Unclassified)
	h.show("card-1", "one", "bearer-a")
	r := savedOwner(t, h.store)
	c := h.remote.history[2]
	if r.Active.Revision != 2 || len(r.Retiring) != 1 || r.Retiring[0].Revision != 1 ||
		c.op != remove || c.bearer != "bearer-a" || c.handle != "card-1" {
		t.Fatal("rebind crossed account boundaries")
	}
	h.bind("a")
	h.report("playing", "three")
	requireSessionError(t, h.owner().Wake("u"), Unclassified)
	if len(h.remote.history) != 4 || h.remote.history[3].op != remove ||
		h.remote.history[3].handle != "card-2" || savedOwner(t, h.store).Active != nil {
		t.Fatal("return to an ambiguous handle created around its fence")
	}
}

func TestOwner_RetirementTakesTurnsAcrossRebinds(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.remote.outcome = func(c cardCall) (bool, error) {
		if c.op == remove {
			return false, &SessionError{Op: remove, Kind: NotSent}
		}
		return true, nil
	}
	for _, seed := range []string{"b", "c", "d"} {
		h.now += 21_000
		h.bind(seed)
		h.report("playing", seed)
		h.wake()
		requireSessionError(t, h.owner().Wake("u"), NotSent)
	}
	var cleaned []string
	for _, c := range h.remote.history {
		if c.op == remove {
			cleaned = append(cleaned, c.bearer)
		}
	}
	if !slices.Equal(cleaned, []string{"bearer-a", "bearer-b", "bearer-c"}) {
		t.Fatalf("cleanup order: %v", cleaned)
	}
}

func TestOwner_HeldRetirementDropsLogin(t *testing.T) {
	for _, stage := range []string{"saved uncertainty", "lost result save"} {
		t.Run(stage, func(t *testing.T) {
			h := newOwnerRig(t)
			h.firstCard()
			h.bind("b")
			h.report("playing", "two")
			h.wake()
			active := savedOwner(t, h.store).Active.Login
			h.remote.outcome = func(c cardCall) (bool, error) {
				return false, &SessionError{Op: c.op, Kind: BearerRejected}
			}
			requireSessionError(t, h.owner().Wake("u"), BearerRejected)
			old := savedOwner(t, h.store).Retiring[0]
			if old.Pending != "" || old.Login.Refresh != "rotated-a" || len(old.RejectedBearers) != 1 {
				t.Fatal("definite refusal left no way to retry cleanup")
			}

			lost := stage == "lost result save"
			h.remote.outcome = func(c cardCall) (bool, error) {
				if c.op != remove || c.handle != "card-1" || c.bearer != "bearer-rotated-a" {
					t.Fatal("cleanup didn't retry with the retired login")
				}
				if lost {
					h.store.failSave = h.store.writes + 1
				}
				return false, &SessionError{Op: remove, Kind: Uncertain}
			}
			err := h.owner().Wake("u")
			requireSessionError(t, err, Uncertain)
			if errors.Is(err, errStore) != lost {
				t.Fatalf("uncertain delete result save: %v", err)
			}
			held := savedOwner(t, h.store).Retiring[0]
			if (held.Login != (auth.Stored{})) != lost || (len(held.RejectedBearers) != 0) != lost {
				t.Fatal("delete result didn't scrub the retired login and bearer history atomically")
			}

			h.now += 21_000
			err = h.owner().Wake("u")
			if (err != nil) != lost || (lost && !strings.Contains(err.Error(), "held and won't retry")) {
				t.Fatalf("recovered hold: %v", err)
			}
			r := savedOwner(t, h.store)
			if len(r.Retiring) != 1 || r.Retiring[0].Revision != old.Revision || r.Retiring[0].Identity != old.Identity ||
				r.Retiring[0].Handle != "card-1" || r.Retiring[0].Pending != remove ||
				r.Retiring[0].Login != (auth.Stored{}) || len(r.Retiring[0].RejectedBearers) != 0 ||
				r.Active.Login != active || len(h.remote.history) != 4 {
				t.Fatal("recovery lost the fence, kept retired credentials or spent another request")
			}
			h.show("card-2", "two", "bearer-b")
		})
	}
}

func TestOwner_RemovalDoesNotReplaySavedIntentOrSeed(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.bindings = auth.Bindings{Complete: true}
	h.wake()
	h.bind("b")
	h.wake()
	if len(h.remote.history) != 2 || len(h.remote.visible) != 0 {
		t.Fatal("re-add replayed deleted playback")
	}
	h.bind("a")
	h.report("playing", "two")
	h.wake()
	r := savedOwner(t, h.store)
	if len(h.remote.history) != 2 || r.Active != nil || len(r.Retiring) != 0 || len(r.Spent) != 1 {
		t.Fatal("reinstall adopted a spent seed")
	}
}

func TestOwner_OnlyExplicitRefusalAllowsDueBearer(t *testing.T) {
	for _, stage := range []string{"refused", "timeout", "rotation save", "refusal save"} {
		t.Run(stage, func(t *testing.T) {
			h := newOwnerRig(t)
			h.firstCard()
			h.now = 3_701_000
			h.report("paused", "one")
			h.refresh = func(_, _ string) (string, string, int64, error) {
				switch stage {
				case "refused":
					return "", "", 0, auth.ErrRenewalRefused
				case "rotation save":
					h.store.failSave = h.store.writes + 1
					return "next", "new-rotation", 7200, nil
				case "refusal save":
					h.store.failSave = h.store.writes + 1
					return "", "", 0, &auth.RenewalRefusal{WaitMs: 60_000}
				default:
					return "", "", 0, errors.New("renewal timed out")
				}
			}
			err := h.owner().Wake("u")
			if stage == "refused" {
				if err != nil || len(h.remote.visible) != 0 || len(h.remote.history) != 2 || h.remote.history[1].bearer != "bearer-a" {
					t.Fatalf("refused renewal couldn't clear: %v", err)
				}
				return
			}
			r := savedOwner(t, h.store)
			if err == nil || len(h.remote.history) != 1 || r.Active.Login.Refresh != "rotated-a" || r.Active.RenewAfterMs != 0 {
				t.Fatal("uncertain renewal used an old bearer or claimed a saved rotation")
			}
			if stage == "refusal save" && (!errors.Is(err, errStore) || h.enqueues != 0) {
				t.Fatalf("failed refusal save continued: err=%v wakes=%d", err, h.enqueues)
			}
			h.show("card-1", "one", "bearer-a")
		})
	}
}

func TestOwner_RenewalWaitAllowsDueBearer(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.now = 3_701_000
	calls := 0
	h.refresh = func(_, _ string) (string, string, int64, error) {
		calls++
		h.now += 500
		return "", "", 0, &auth.RenewalRefusal{WaitMs: 60_000}
	}
	h.remote.outcome = func(c cardCall) (bool, error) {
		r := savedOwner(t, h.store)
		if c.bearer != "bearer-a" || r.Active.RenewAfterMs != 3_761_500 || r.RateUntilMs != 0 {
			t.Errorf("bearer or deadline at dispatch: bearer=%q retry=%d cooldown=%d", c.bearer, r.Active.RenewAfterMs, r.RateUntilMs)
		}
		return true, nil
	}
	h.report("playing", "two")
	h.wake()
	h.now += 1_000
	h.report("playing", "three")
	h.wake()
	h.show("card-1", "three", "bearer-a")
	h.now += 1_000
	h.report("paused", "three")
	h.wake()
	if calls != 1 || len(h.remote.history) != 4 || h.remote.history[3].op != remove || len(h.remote.visible) != 0 {
		t.Fatalf("renewal wait: token calls=%d sends=%d visible=%d", calls, len(h.remote.history), len(h.remote.visible))
	}
}

func TestOwner_RenewalWaitParksWithoutUsableBearer(t *testing.T) {
	for _, state := range []string{"absent", "expired", "rejected"} {
		t.Run(state, func(t *testing.T) {
			h := newOwnerRig(t)
			if state != "absent" {
				h.firstCard()
				h.now = 3_701_000
				r := savedOwner(t, h.store)
				if state == "expired" {
					r.Active.Login.ExpiresAt = h.now / 1000
				} else {
					r.Active.RejectedBearers = []bindingID{identify("bearer-a", "")}
				}
				if err := h.store.SaveOwner("u", r); err != nil {
					t.Fatal(err)
				}
			}
			sends := len(h.remote.history)
			calls := 0
			h.refresh = func(_, _ string) (string, string, int64, error) {
				calls++
				return "", "", 0, &auth.RenewalRefusal{WaitMs: 60_000}
			}
			h.report("playing", "two")
			h.enqueues = 0
			o := h.owner()
			o.armPublishWake = func(string, int64) error {
				t.Error("token wait armed a publisher alarm")
				return nil
			}
			if err := o.Wake("u"); !errors.Is(err, auth.ErrRenewalRefused) || h.enqueues != 1 {
				t.Fatalf("parked revision: wakes=%d err=%v", h.enqueues, err)
			}
			h.now += 59_999
			if err := o.Wake("u"); err != nil || calls != 1 || len(h.remote.history) != sends || h.enqueues != 1 {
				t.Fatalf("inside the wait: calls=%d sends=%d wakes=%d err=%v", calls, len(h.remote.history), h.enqueues, err)
			}
			h.now++
			h.refresh = func(_, _ string) (string, string, int64, error) {
				calls++
				return "new-bearer", "new-rotation", 7200, nil
			}
			h.wake()
			r := savedOwner(t, h.store)
			if calls != 2 || len(h.remote.history) != sends+1 || r.Active.RenewAfterMs != 0 {
				t.Fatalf("renewal recovery: calls=%d sends=%d deadline=%d", calls, len(h.remote.history), r.Active.RenewAfterMs)
			}
			h.show("card-1", "two", "new-bearer")
		})
	}
}

func TestOwner_ParkedRetireeDoesNotInheritOrDelayActiveWork(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	r := savedOwner(t, h.store)
	r.Active.Login.ExpiresAt = h.now / 1000
	if err := h.store.SaveOwner("u", r); err != nil {
		t.Fatal(err)
	}
	h.now += 1_000
	h.report("playing", "two")
	var renewals []string
	h.refresh = func(_, seed string) (string, string, int64, error) {
		renewals = append(renewals, seed)
		if seed == "rotated-a" {
			return "", "", 0, &auth.RenewalRefusal{WaitMs: 60_000}
		}
		return "bearer-b", "rotated-b", 7200, nil
	}
	if err := h.owner().Wake("u"); !errors.Is(err, auth.ErrRenewalRefused) || len(h.remote.history) != 1 {
		t.Fatalf("parked old account: sends=%d err=%v", len(h.remote.history), err)
	}
	h.bind("b")
	h.wake()
	h.now += 1_000
	h.report("playing", "three")
	h.wake()
	h.show("card-2", "three", "bearer-b")
	r = savedOwner(t, h.store)
	if !slices.Equal(renewals, []string{"rotated-a", "b"}) || len(h.remote.history) != 3 ||
		len(r.Retiring) != 1 || r.Retiring[0].RenewAfterMs != 161_000 || r.Active.RenewAfterMs != 0 {
		t.Fatalf("isolated revision waits: renewals=%v retiring=%d sends=%d", renewals, len(r.Retiring), len(h.remote.history))
	}
}

func TestOwner_FirstRenewalRefusalDoesNotSpendSeed(t *testing.T) {
	for _, stage := range []string{"refused", "unknown", "refusal write lost"} {
		t.Run(stage, func(t *testing.T) {
			h := newOwnerRig(t)
			refresh := h.refresh
			h.refresh = func(_, _ string) (string, string, int64, error) {
				switch stage {
				case "unknown":
					return "", "", 0, errors.New("renewal timed out")
				case "refusal write lost":
					h.store.failSave = h.store.writes + 1
				}
				return "", "", 0, auth.ErrRenewalRefused
			}
			h.report("playing", "one")
			if err := h.owner().Wake("u"); err == nil || len(h.remote.history) != 0 {
				t.Fatalf("first renewal reached the session route: %v", err)
			}
			h.bindings = auth.Bindings{Complete: true}
			h.wake()
			h.bind("a")
			h.refresh = refresh
			h.report("playing", "two")
			h.wake()
			if stage == "refused" {
				h.show("card-1", "two", "bearer-a")
			} else if len(h.remote.history) != 0 || len(savedOwner(t, h.store).Spent) != 1 {
				t.Fatal("uncertain first renewal let the same seed through")
			}
		})
	}
}

func TestOwner_PauseBeforeFirstRenewalKeepsSeed(t *testing.T) {
	h := newOwnerRig(t)
	h.report("playing", "one")
	o := h.owner()
	paused := false
	o.ReadIntent = func(user string) (Intent, bool, error) {
		if s := savedOwner(t, h.store).Active; s != nil && s.RenewalTried && !paused {
			h.report("paused", "one")
			paused = true
		}
		return h.intent(user)
	}
	o.Refresh = refreshFunc(func(_, _ string) (string, string, int64, error) {
		t.Fatal("renewed after pause")
		return "", "", 0, nil
	})
	if err := o.Wake("u"); err != nil || !paused || len(h.remote.history) != 0 {
		t.Fatalf("canceled first play: %v", err)
	}
	h.load.Epoch = "two"
	h.bindings = auth.Bindings{Complete: true}
	h.wake()
	h.load.Epoch = "three"
	h.bind("a")
	h.report("playing", "two")
	h.wake()
	h.show("card-1", "two", "bearer-a")
}

func TestOwner_BlankBearerPreservesRotation(t *testing.T) {
	h := newOwnerRig(t)
	h.report("playing", "one")
	h.refresh = func(_, _ string) (string, string, int64, error) { return " \t", "r2", 7200, nil }
	err := h.owner().Wake("u")
	s := savedOwner(t, h.store).Active
	if err == nil || s.Login.Refresh != "r2" || s.Login.Access != "" || len(h.remote.history) != 0 {
		t.Fatalf("blank bearer escaped or lost a rotation: %v", err)
	}
	h.now += 5000
	h.refresh = func(_, token string) (string, string, int64, error) { return token + "+/=", "", 7200, nil }
	h.wake()
	h.show("card-1", "one", "r2+/=")
}

func TestOwner_RefreshReloadsGrantBindingAndIntent(t *testing.T) {
	for _, change := range []string{"grant gone", "grant unreadable", "rebind", "pause", "skip", "expires"} {
		t.Run(change, func(t *testing.T) {
			h := newOwnerRig(t)
			h.report("playing", "one")
			h.refresh = func(_, _ string) (string, string, int64, error) {
				switch change {
				case "grant gone":
					h.grant = false
				case "grant unreadable":
					h.grantErr = errStore
				case "rebind":
					h.bind("b")
				case "pause":
					h.report("paused", "one")
				case "skip":
					h.report("playing", "two")
				case "expires":
					h.now += 3_630_000
				}
				return "bearer-a", "rotated", 7200, nil
			}
			err := h.owner().Wake("u")
			r := savedOwner(t, h.store)
			if r.Active.Revision != 1 || r.Active.Login.Seed != "a" || r.Active.Login.Refresh != "rotated" ||
				(errors.Is(err, errStore) != (change == "grant unreadable")) {
				t.Fatalf("refresh result crossed revisions or lost a read error: %v", err)
			}
			if change == "skip" {
				h.show("card-1", "two", "bearer-a")
			} else if len(h.remote.history) != 0 {
				t.Fatal("stale playback published after renewal")
			}
		})
	}
}

func TestOwner_ReservationRechecksIntentAndEpoch(t *testing.T) {
	for _, change := range []string{"pause", "load"} {
		t.Run(change, func(t *testing.T) {
			h := newOwnerRig(t)
			o := h.owner()
			h.firstCard()
			h.report("playing", "two")
			writes := h.store.writes
			read := o.ReadLoad
			injected := false
			o.ReadLoad = func() (LoadState, bool, error) {
				if h.store.writes == writes+1 && !injected {
					injected = true
					if change == "pause" {
						h.report("paused", "two")
					} else {
						h.load.Epoch = "two"
					}
				}
				return read()
			}
			err := o.Wake("u")
			r := savedOwner(t, h.store)
			h.show("card-1", "one", "bearer-a")
			if !injected || len(h.remote.history) != 1 {
				t.Fatal("sent the card after its reservation became stale")
			}
			if change == "load" {
				if !errors.Is(err, errLoadChanged) || r.Active.Pending != update {
					t.Fatalf("outgoing load cleared a reservation: %v", err)
				}
			} else if err != nil || r.Active.Pending != "" || len(r.AttemptMs) != 1 {
				t.Fatalf("unsent reservation was not rolled back: %v", err)
			}
		})
	}
}

func TestOwner_PauseDuringArtReadAbortsPublish(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.now = 3_701_000
	h.report("playing", "two")
	renewed, paused := false, false
	h.refresh = func(_, _ string) (string, string, int64, error) {
		renewed = true
		return "bearer-next", "r2", 7200, nil
	}
	o := h.owner()
	o.readArt = func(_ string, _ Intent, _ uint64) (artSelection, error) {
		if renewed && !paused {
			paused = true
			h.report("paused", "two")
		}
		return artSelection{image: "https://example.test/cover"}, nil
	}
	if err := o.Wake("u"); err != nil || !paused || len(h.remote.history) != 1 {
		t.Fatalf("pause during art read spent a session request: %v", err)
	}
	h.show("card-1", "one", "bearer-a")
	h.wake()
	if len(h.remote.visible) != 0 {
		t.Fatal("delivered pause left a visible card")
	}
}

func TestOwner_DispatchDoesNotRereadArt(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	o := h.owner()
	o.readArt = func(_ string, _ Intent, _ uint64) (artSelection, error) {
		if savedOwner(t, h.store).Active.Pending != "" {
			t.Error("art read after the dispatch reservation")
		}
		return artSelection{image: "https://example.test/cover"}, nil
	}
	if err := o.Wake("u"); err != nil {
		t.Fatal(err)
	}
	h.show("card-1", "two", "bearer-a")
	if h.remote.visible["card-1"].card.LargeImage != "https://example.test/cover" {
		t.Fatal("resolved art was dropped before dispatch")
	}
}

func TestOwner_DeadlineCrossesAtFinalFence(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	o := h.owner()
	readLoad := o.ReadLoad
	o.ReadLoad = func() (LoadState, bool, error) {
		if savedOwner(t, h.store).Active.Pending == update {
			h.now = 3_730_000
		}
		return readLoad()
	}
	if err := o.Wake("u"); err != nil || h.now != 3_730_000 || len(h.remote.history) != 1 {
		t.Fatalf("expired play spent a session request: %v", err)
	}
	h.show("card-1", "one", "bearer-a")
}

func TestOwner_EpochChangeClearsWithoutReplayingIntent(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	outgoing := h.owner()
	h.load.Epoch, h.load.Ready = "two", false
	h.wake()
	if err := outgoing.Wake("u"); err != nil || len(h.remote.history) != 1 {
		t.Fatalf("unready load sent a request: %v", err)
	}
	h.load.Ready = true
	h.wake()
	h.wake()
	if len(h.remote.history) != 2 || len(h.remote.visible) != 0 || h.remote.history[1].op != remove {
		t.Fatal("pre-load playback returned or left its old card around")
	}
}

func TestOwner_UnreadableBindingsHoldLiveCard(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("playing", "two")
	h.bindings, h.bindingErr = auth.Bindings{Complete: true}, errStore
	if err := h.owner().Wake("u"); !errors.Is(err, errStore) {
		t.Fatalf("binding read: %v", err)
	}
	r := savedOwner(t, h.store)
	if r.Active == nil || r.Active.Revision != 1 || r.Active.Login.Refresh != "rotated-a" ||
		len(r.Retiring) != 0 || len(h.remote.history) != 1 {
		t.Fatal("unreadable bindings changed credentials or sent a session request")
	}
	h.show("card-1", "one", "bearer-a")
	h.bindingErr = nil
	h.bind("a")
	h.wake()
	h.show("card-1", "two", "bearer-a")
}

func TestOwner_UnreadableBindingsStillClearOnPause(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.report("paused", "one")
	h.bindings, h.bindingErr = auth.Bindings{}, errStore
	if err := h.owner().Wake("u"); !errors.Is(err, errStore) {
		t.Fatalf("binding read: %v", err)
	}
	if len(h.remote.history) != 2 || h.remote.history[1].op != remove || len(h.remote.visible) != 0 {
		t.Fatal("binding read failure hid a delivered pause")
	}
}

func TestOwner_LookDoesNotReplaceBinding(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	b := h.bindings.Active["u"]
	b.Config = `{"details":"{track} remaster","buttons":[{"label":"one","url":"https://example.test"}]}`
	h.bindings.Active["u"] = b
	h.wake()
	h.show("card-1", "one remaster", "bearer-a")
	b.Config = `{"details":"{track} remaster","buttons":[{"label":"two","url":"https://example.test"}]}`
	h.bindings.Active["u"] = b
	h.wake()
	writes := h.store.writes
	h.now += 1000
	h.report("playing", "one")
	h.wake()
	if len(h.remote.history) != 3 || h.remote.visible["card-1"].card.Buttons[0].Label != "two" || writes != h.store.writes {
		t.Fatal("button edit was lost or an idle wake wrote through timestamp drift")
	}
	b.Config = `{"details":`
	h.bindings.Active["u"] = b
	h.report("playing", "two")
	h.wake()
	h.show("card-1", "two remaster", "bearer-a")
	r := savedOwner(t, h.store)
	if r.Active.Revision != 1 || r.Active.Login.Refresh != "rotated-a" || r.NextRevision != 1 {
		t.Fatal("style changes replaced the credential")
	}
}

func TestOwner_FifthAttemptReservedForClear(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	for _, title := range []string{"two", "three", "four", "five"} {
		h.report("playing", title)
		h.wake()
	}
	h.show("card-1", "four", "bearer-a")
	h.report("paused", "five")
	h.remote.outcome = func(c cardCall) (bool, error) {
		return false, &SessionError{Op: c.op, Kind: NotSent}
	}
	requireSessionError(t, h.owner().Wake("u"), NotSent)
	if len(h.remote.history) != 5 || h.remote.history[4].op != remove {
		t.Fatal("last bucket slot didn't go to clear")
	}
	h.now += 20_000
	h.remote.outcome = nil
	h.wake()
	h.show("card-1", "four", "bearer-a")
	if len(h.remote.history) != 5 {
		t.Fatal("clear retried while the bucket was full")
	}
	h.now++
	h.wake()
	if len(h.remote.history) != 6 || h.remote.history[5].op != remove || len(h.remote.visible) != 0 {
		t.Fatal("clear didn't retry after the bucket rolled over")
	}
}

func TestOwner_RateLimitSurvivesRebindAndRestart(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.remote.outcome = func(c cardCall) (bool, error) {
		h.now += 27_000
		return false, &SessionError{Op: c.op, Kind: Throttled, WaitMs: 12_500}
	}
	h.report("playing", "two")
	requireSessionError(t, h.owner().Wake("u"), Throttled)
	h.bind("b")
	h.report("playing", "three")
	h.now = 139_499
	h.wake()
	if len(h.remote.history) != 2 || savedOwner(t, h.store).RateUntilMs != 139_500 {
		t.Fatal("429 wait used callback time or did not fence the listener")
	}
	h.now++
	h.remote.outcome = nil
	h.wake()
	h.show("card-3", "three", "bearer-b")
}

func TestOwner_LegacyKnownHandleOnlyClears(t *testing.T) {
	h := newOwnerRig(t)
	h.store = legacyFixture(t)
	h.bind("seed")
	h.remote.visible["old-handle"] = cardCall{bearer: "prior"}
	h.wake()
	h.wake()
	r := savedOwner(t, h.store)
	if len(h.remote.history) != 1 || h.remote.history[0].op != remove ||
		len(h.remote.visible) != 0 || r.Active.Handle != "" || r.Active.Login.Refresh != "rotated" {
		t.Fatal("legacy import replayed a snapshot or lost the preserved credential")
	}
}

func TestOwner_LegacyCreateAmbiguitySurvivesInterruptedImport(t *testing.T) {
	for _, history := range []string{"rejected", "accepted without reply", "seed only", "new install"} {
		t.Run(history, func(t *testing.T) {
			h := newOwnerRig(t)
			if history != "new install" {
				h.store = legacyFixture(t)
				h.bind("seed")
				h.store.rows["presence:u"] = json.RawMessage(`{"SessionToken":"","Fails":1}`)
				h.store.failDrop = "playback:u"
			}
			hold := history == "rejected" || history == "accepted without reply"
			if history == "accepted without reply" {
				h.remote.visible["unrecorded"] = cardCall{bearer: "prior", card: Activity{Details: "Old song"}}
			}
			if history == "seed only" {
				h.store.rows["token:u"] = json.RawMessage(`{"Seed":"seed","Refresh":"seed","ClientID":"app","Access":"","ExpiresAt":0,"Dead":false}`)
				delete(h.store.rows, "playback:u")
				delete(h.store.rows, "presence:u")
				h.store.failDrop = "token:u"
			}
			if history != "new install" {
				if err := h.owner().Wake("u"); !errors.Is(err, errStore) {
					t.Fatalf("interrupted import: %v", err)
				}
				h.store.failDrop = ""
			}
			h.report("playing", "fresh")
			h.wake()
			r := savedOwner(t, h.store)
			if hold {
				if len(h.remote.history) != 0 || r.Active.Pending != create || r.Active.Login.Refresh != "rotated" {
					t.Fatal("fresh report opened an ambiguous legacy create")
				}
				return
			}
			if len(h.remote.history) != 1 || r.Active.Pending != "" || h.remote.history[0].card.Details != "fresh" {
				t.Fatal("first create held for a listener without legacy playback")
			}
		})
	}
}
