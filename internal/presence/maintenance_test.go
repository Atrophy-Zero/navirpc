package presence

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"atrophy/navirpc/internal/auth"
)

func TestScan_ContinuesPastRemovedCursor(t *testing.T) {
	names := []string{"z", "a", "c", "a"}
	if got := nextUsers(names, "b", 2); !slices.Equal(got, []string{"c", "z"}) {
		t.Fatalf("after removal: %v", got)
	}
	if got := nextUsers(names, "z", 4); !slices.Equal(got, []string{"a", "c", "z"}) {
		t.Fatalf("wrapped page: %v", got)
	}
}

func TestScan_FailedWakeStillVisitsTail(t *testing.T) {
	names := []string{"a", "b", "c", "d"}
	budget := 1
	var visited []string
	full := errors.New("queue full")
	wake := func(user string) error {
		budget--
		visited = append(visited, user)
		if user == "b" {
			return full
		}
		return nil
	}
	withinBudget := func() bool { return budget > 0 }
	after, err := ScanUsers(names, "a", 4, withinBudget, wake)
	if after != "b" || !errors.Is(err, full) || !slices.Equal(visited, []string{"b"}) {
		t.Fatalf("first page: after=%q visited=%v err=%v", after, visited, err)
	}
	budget = 4
	after, err = ScanUsers(names, after, 2, withinBudget, wake)
	if after != "d" || err != nil || !slices.Equal(visited, []string{"b", "c", "d"}) {
		t.Fatalf("second page: after=%q visited=%v err=%v", after, visited, err)
	}
	after, err = ScanUsers(names, after, 2, withinBudget, wake)
	if after != "b" || !errors.Is(err, full) || !slices.Equal(visited, []string{"b", "c", "d", "a", "b"}) {
		t.Fatalf("retry page: after=%q visited=%v err=%v", after, visited, err)
	}
}

func TestMissedWake_RecoversSavedPlay(t *testing.T) {
	h := newOwnerRig(t)
	full := errors.New("queue full")
	var queued []string
	available := false
	enqueue := func(user string) error {
		if !available {
			return full
		}
		queued = append(queued, user)
		return nil
	}
	h.report("playing", "one")
	if err := enqueue("u"); !errors.Is(err, full) || len(queued) != 0 {
		t.Fatalf("report enqueue: %v err=%v", queued, err)
	}
	available = true
	if _, err := ScanUsers([]string{"u", "u"}, "u", 1, func() bool { return true }, enqueue); err != nil ||
		!slices.Equal(queued, []string{"u"}) {
		t.Fatalf("recovery enqueue: %v err=%v", queued, err)
	}
	if err := h.owner().Wake(queued[0]); err != nil {
		t.Fatal(err)
	}
	h.show("card-1", "one", "bearer-a")
}

func TestScan_ClearSurvivesIntentExpiry(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	h.now += 1000
	h.report("paused", "one")
	h.remote.outcome = func(cardCall) (bool, error) { return false, &SessionError{Op: remove, Kind: NotSent} }
	requireSessionError(t, h.owner().Wake("u"), NotSent)
	h.show("card-1", "one", "bearer-a")

	// by the time the next task runs the intent row is gone, the handle still owes us a clear
	h.now += 61 * 60 * 1000
	delete(h.store.rows, IntentPrefix+"u")
	h.remote.outcome = nil
	if _, err := ScanUsers([]string{"u"}, "", 1, func() bool { return true }, h.owner().Wake); err != nil {
		t.Fatal(err)
	}
	r := savedOwner(t, h.store)
	if len(h.remote.visible) != 0 || r.Active.Handle != "" || r.Active.Login.Refresh != "rotated-rotated-a" {
		t.Fatalf("late clear: visible=%d held=%v", len(h.remote.visible), r.Active.Handle != "")
	}
	writes := h.store.writes
	h.wake()
	if len(h.remote.history) != 3 || h.store.writes != writes {
		t.Fatalf("idle wake: calls=%d writes=%d", len(h.remote.history), h.store.writes-writes)
	}
}

func TestScan_RemovedOwnerBehindIdleMembers(t *testing.T) {
	h := newOwnerRig(t)
	h.firstCard()
	delete(h.bindings.Active, "u")
	delete(h.bindings.Members, "u")
	h.load.Epoch = "two"
	var names []string
	for _, user := range []string{"al", "bea", "cam", "dee"} {
		h.bindings.Active[user] = auth.Binding{Seed: "seed-" + user, ClientID: "app"}
		h.bindings.Members[user] = true
		if err := h.owner().Wake(user); err != nil {
			t.Fatal(err)
		}
		names = append(names, user)
	}
	for key := range h.store.rows {
		if user, ok := strings.CutPrefix(key, OwnerPrefix); ok {
			names = append(names, user)
		}
	}
	writes := h.store.writes
	after, err := ScanUsers(names, "", 4, func() bool { return true }, h.owner().Wake)
	if after != "dee" || err != nil || h.store.writes != writes || len(h.remote.history) != 1 {
		t.Fatalf("idle page: after=%q err=%v writes=%d calls=%d", after, err, h.store.writes-writes, len(h.remote.history))
	}
	after, err = ScanUsers(names, after, 4, func() bool { return true }, h.owner().Wake)
	if after != "cam" || err != nil || len(h.remote.visible) != 0 || len(h.remote.history) != 2 {
		t.Fatalf("cleanup page: after=%q err=%v visible=%d calls=%d", after, err, len(h.remote.visible), len(h.remote.history))
	}
}

func TestWakeCovered(t *testing.T) {
	if !WakeCovered("pending", nil) || WakeCovered("running", nil) ||
		WakeCovered("failed", nil) || WakeCovered("pending", errStore) {
		t.Fatal("only a confirmed pending task covers a wake")
	}
}
