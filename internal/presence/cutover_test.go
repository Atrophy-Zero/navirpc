package presence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"atrophy/navirpc/internal/art"
	"atrophy/navirpc/internal/auth"
)

type cutoverKV struct {
	rows       map[string]json.RawMessage
	failGet    string
	failSet    string
	failDelete string
	artTTL     int64
}

func (s *cutoverKV) Get(key string) ([]byte, bool, error) {
	if s.failGet == key {
		return nil, false, errStore
	}
	b, found := s.rows[key]
	return b, found, nil
}

func (s *cutoverKV) Set(key string, b []byte) error {
	if s.failSet == key {
		return errStore
	}
	s.rows[key] = bytes.Clone(b)
	return nil
}

func (s *cutoverKV) SetWithTTL(key string, b []byte, seconds int64) error {
	s.artTTL = seconds
	return s.Set(key, b)
}

func (s *cutoverKV) Delete(key string) error {
	if s.failDelete == key {
		return errStore
	}
	delete(s.rows, key)
	return nil
}

func (s *cutoverKV) List(prefix string) ([]string, error) {
	var keys []string
	for key := range s.rows {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

type cutoverTask struct {
	id, queue, payload string
}

type cutoverRig struct {
	t *testing.T
	Runtime
	store     *cutoverKV
	now       time.Time
	granted   bool
	policy    art.Policy
	renewals  int
	remote    *remoteCards
	queues    []string
	pending   []cutoverTask
	status    map[string]string
	scheduled string
	refuse    string
}

func newCutover(t *testing.T) *cutoverRig {
	t.Helper()
	h := &cutoverRig{
		t: t, now: time.UnixMilli(100_500), granted: true, status: make(map[string]string),
		store:  &cutoverKV{rows: make(map[string]json.RawMessage)},
		remote: &remoteCards{visible: make(map[string]cardCall)},
	}
	h.Runtime = Runtime{
		KV: h.store, Now: func() time.Time { return h.now },
		ReadBindings: func() (auth.Bindings, error) {
			return auth.ParseBindings(`[{"username":"u","token":"seed"}]`, "app"), nil
		},
		HasGrant: func(string) (bool, error) { return h.granted, nil },
		Refresh: refreshFunc(func(_, seed string) (string, string, int64, error) {
			h.renewals++
			return "bearer", "rotated-" + seed, 7200, nil
		}),
		Publisher:   h.remote,
		ArtPolicy:   func() art.Policy { return h.policy },
		Schedule:    func(_, epoch, _ string) error { h.scheduled = epoch; return nil },
		CreateQueue: h.register,
		Enqueue:     h.enqueue,
		TaskStatus:  func(id string) (string, error) { return h.status[id], nil },
	}
	return h
}

func (h *cutoverRig) register(queue string) error {
	h.queues = append(h.queues, queue)
	return nil
}

func (h *cutoverRig) enqueue(queue string, payload []byte) (string, error) {
	if len(payload) == 0 || !slices.Contains(h.queues, queue) || string(payload) == h.refuse {
		return "", errors.New("task refused")
	}
	id := fmt.Sprint(len(h.status) + 1)
	h.pending = append(h.pending, cutoverTask{id, queue, string(payload)})
	h.status[id] = "pending"
	return id, nil
}

func (h *cutoverRig) step() error {
	h.t.Helper()
	if len(h.pending) == 0 {
		h.t.Fatal("no queued task")
	}
	t := h.pending[0]
	h.pending = h.pending[1:]
	h.status[t.id] = "running"
	err := h.Execute(t.queue, []byte(t.payload))
	h.status[t.id] = "completed"
	if err != nil {
		h.status[t.id] = "failed"
	}
	return err
}

func (h *cutoverRig) drain() {
	h.t.Helper()
	for n := 0; n < 24 && len(h.pending) != 0; n++ {
		h.must(h.step())
	}
	if len(h.pending) != 0 {
		h.t.Fatal("queue did not settle")
	}
}

func (h *cutoverRig) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *cutoverRig) advance(seconds int) { h.now = h.now.Add(time.Duration(seconds) * time.Second) }

func (h *cutoverRig) play(state, player, track string) error {
	return h.PlaybackReport("u", h.now.Unix(), cutoverReport(state, player, track))
}

func cutoverReport(state, player, track string) Report {
	return Report{
		State: state, Player: player, TrackID: track,
		Track: Track{Title: track, Artist: "Artist", Album: "Album", DurationMs: 30_000},
	}
}

func (h *cutoverRig) ownerRecord() OwnerRecord {
	h.t.Helper()
	o, found, err := (runtimeStore{h.KV}).LoadOwner("u")
	if err != nil || !found {
		h.t.Fatalf("owner record: found=%v err=%v", found, err)
	}
	return o
}

func (h *cutoverRig) intentRecord() Intent {
	h.t.Helper()
	i, found, err := (runtimeStore{h.KV}).intent("u")
	if err != nil || !found {
		h.t.Fatalf("intent record: found=%v err=%v", found, err)
	}
	return i
}

func (h *cutoverRig) show(handle, title string) {
	h.t.Helper()
	c, found := h.remote.visible[handle]
	if !found || c.card.Details != title || c.bearer != "bearer" || len(h.remote.visible) != 1 {
		h.t.Fatalf("visible card: found=%v title=%q bearer=%q cards=%d", found, c.card.Details, c.bearer, len(h.remote.visible))
	}
	if o := h.ownerRecord(); o.Active.Handle != handle || o.Active.Login.Refresh != "rotated-seed" {
		h.t.Fatal("handle or rotation missing from owner")
	}
}

func TestCutover_StartupKeepsOnlyFreshReports(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	if !slices.Equal(h.queues, []string{"publish-0", "publish-1", "scan", "art"}) {
		t.Fatalf("queues: %v", h.queues)
	}
	h.advance(1)
	h.must(h.play("playing", "laptop", "old"))
	h.drain()
	h.show("card-1", "old")
	oldEpoch := h.scheduled
	h.advance(1)
	fence := h.now.Unix()
	h.queues = nil
	h.CreateQueue = func(queue string) error {
		h.must(h.register(queue))
		if queue == "publish-0" {
			h.must(h.Execute("publish-0", []byte("u")))
			h.must(h.play("playing", "laptop", "fence-second"))
			if len(h.remote.history) != 1 || len(h.pending) != 0 {
				t.Fatal("startup wake ran before ready")
			}
			h.advance(1)
			h.must(h.play("playing", "phone", "fresh"))
		}
		return nil
	}
	h.must(h.Start())
	h.must(h.Tick(ScheduleID, oldEpoch, true))
	h.must(h.PlaybackReport("u", fence, cutoverReport("playing", "laptop", "late")))
	if len(h.pending) != 1 || h.pending[0].queue != scanQueue {
		t.Fatalf("stale timer or report queued work: %v", h.pending)
	}
	if err := h.Execute("publish-1", []byte("u")); err == nil {
		t.Fatal("wrong lane accepted")
	}
	h.drain()
	h.show("card-1", "fresh")
	if len(h.remote.history) != 2 || h.remote.history[1].op != update || h.renewals != 1 {
		t.Fatal("reload replayed a report, created again or renewed the binding")
	}
}

func TestCutover_FailedInitLeavesWorkersClosed(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.advance(1)
	h.must(h.play("playing", "phone", "one"))
	old := bytes.Clone(h.store.rows[LoadKey])
	h.queues, h.store.failSet = nil, LoadKey
	if err := h.Start(); !errors.Is(err, errStore) || len(h.queues) != 0 || !bytes.Equal(old, h.store.rows[LoadKey]) {
		t.Fatalf("first fence failure: queues=%v err=%v", h.queues, err)
	}
	h.store.failSet = ""
	h.CreateQueue = func(queue string) error {
		if queue == "publish-1" {
			return errStore
		}
		return h.register(queue)
	}
	if err := h.Start(); !errors.Is(err, errStore) {
		t.Fatalf("partial queue registration: %v", err)
	}
	h.drain()
	if len(h.remote.history) != 0 || h.renewals != 0 || h.store.rows[OwnerPrefix+"u"] != nil {
		t.Fatal("partial startup touched the owner")
	}
}

func TestCutover_ScanRecoversLatestPlay(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.must(h.play("playing", "laptop", "one"))
	h.remote.outcome = func(c cardCall) (bool, error) {
		return false, &SessionError{Op: c.op, Kind: Throttled, WaitMs: 2000}
	}
	requireSessionError(t, h.step(), Throttled)
	first := h.remote.history[0]
	if first.op != create || first.card.Details != "one" || len(h.remote.visible) != 0 {
		t.Fatal("laptop's first create wasn't refused before takeover")
	}
	h.advance(1)
	h.refuse = "u"
	if err := h.play("starting", "phone", "two"); err == nil || len(h.pending) != 0 {
		t.Fatalf("failed enqueue escaped report: %v", err)
	}
	h.refuse = ""
	h.advance(1)
	h.must(h.play("stopped", "laptop", "one"))
	h.remote.outcome = nil
	h.advance(15)
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	if len(h.pending) != 1 || h.pending[0].payload != scanPayload {
		t.Fatalf("duplicate timer wakes: %v", h.pending)
	}
	h.drain()
	h.show("card-2", "two")
	if len(h.remote.history) != 2 {
		t.Fatal("scan spent an extra session request")
	}
}

func TestCutover_FailedPauseCannotExtendPlay(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.refuse = "u"
	if err := h.play("playing", "phone", "one"); err == nil {
		t.Fatal("missed wake reported success")
	}
	h.refuse = ""
	h.advance(1)
	h.store.failSet = IntentPrefix + "u"
	if err := h.play("paused", "phone", "one"); !errors.Is(err, errStore) || len(h.pending) != 0 || h.renewals != 0 {
		t.Fatalf("failed pause save spent work: %v", err)
	}
	h.store.failSet = ""
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.drain()
	h.show("card-1", "one")
	h.advance(59)
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.drain()
	if len(h.remote.visible) != 0 || h.ownerRecord().Active.Handle != "" || h.renewals != 1 {
		t.Fatal("old play survived its own deadline")
	}
	if h.store.rows[IntentPrefix+"u"] == nil || h.store.artTTL != 0 {
		t.Fatal("intent watermark went through the TTL store")
	}
}

func TestCutover_StopAfterPauseRejectsOlderResume(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.advance(1)
	h.must(h.play("playing", "phone", "one"))
	h.drain()
	h.advance(1)
	h.must(h.play("paused", "phone", "one"))
	h.drain()
	paused := h.intentRecord()
	h.now = time.Unix(104, 0)
	h.must(h.play("stopped", "phone", "one"))
	stopped := h.intentRecord()
	if stopped.Playing || stopped.Report.State != "stopped" || stopped.Report.AtMs != 104_000 || stopped.Seq != paused.Seq {
		t.Fatalf("stop watermark: playing=%v state=%q at=%d seq=%d", stopped.Playing, stopped.Report.State, stopped.Report.AtMs, stopped.Seq)
	}

	// the original play expired at 161, the queued resume would still have until 163
	h.now = time.Unix(162, 0)
	h.must(h.PlaybackReport("u", 103, cutoverReport("playing", "phone", "one")))
	h.drain()
	if i := h.intentRecord(); i.Playing || i.Report != stopped.Report || i.Seq != stopped.Seq || h.store.artTTL != 0 {
		t.Fatal("older resume replaced the durable stop")
	}
	if len(h.remote.visible) != 0 || len(h.remote.history) != 2 || h.remote.history[1].op != remove {
		t.Fatalf("stop after pause: visible=%d requests=%d", len(h.remote.visible), len(h.remote.history))
	}
}

func TestCutover_FirstStopRejectsOlderPlay(t *testing.T) {
	h := newCutover(t)
	h.must(h.store.Set(IntentPrefix+"u", []byte(`{
		"Epoch":"previous","Seq":4,"Playing":true,"Displaced":null,
		"Report":{"Player":"phone","TrackID":"old","State":"playing","AtMs":99000,"PositionMs":0,"Rate":1,
		"Track":{"Title":"old","Artist":"Artist","AlbumArtist":"","Album":"","RGID":"","AlbumID":"","DurationMs":30000}}
	}`)))
	h.must(h.Start())
	h.drain()
	h.advance(2)
	h.must(h.play("stopped", "phone", "one"))
	if i := h.intentRecord(); i.Epoch != h.scheduled || i.Playing || i.Seq != 0 || len(h.pending) != 0 {
		t.Fatalf("first stop queued playback: playing=%v seq=%d queued=%d", i.Playing, i.Seq, len(h.pending))
	}
	h.must(h.PlaybackReport("u", 101, cutoverReport("playing", "phone", "one")))
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.drain()
	if len(h.remote.history) != 0 || h.renewals != 0 {
		t.Fatal("older play got past the first stop")
	}

	h.must(h.play("playing", "phone", "one"))
	h.drain()
	h.show("card-1", "one")
}

func TestCutover_UnmatchedExpiryLeavesDisplacedPlayAlone(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.advance(1)
	h.must(h.play("playing", "laptop", "one"))
	h.advance(1)
	h.must(h.play("playing", "phone", "two"))
	h.drain()
	h.show("card-1", "two")
	current := h.intentRecord()
	h.advance(3)
	h.must(h.play("expired", "laptop", "three"))
	h.must(h.PlaybackReport("u", 103, cutoverReport("playing", "laptop", "three")))
	h.must(h.PlaybackReport("u", 104, cutoverReport("playing", "laptop", "one")))
	if i := h.intentRecord(); i.Report != current.Report || i.Seq != current.Seq || len(h.pending) != 0 {
		t.Fatal("expiry or delayed progress displaced the current card")
	}
	h.must(h.PlaybackReport("u", 104, cutoverReport("starting", "laptop", "four")))
	h.drain()
	h.show("card-1", "four")
}

func TestCutover_CaseDistinctPlayersSurviveIntentRead(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.advance(1)
	h.must(h.play("starting", "Phone", "upper"))
	h.advance(1)
	h.must(h.play("starting", "phone", "lower"))
	h.advance(1)
	h.must(h.play("starting", "laptop", "current"))
	h.drain()
	h.show("card-1", "current")
	i := h.intentRecord()
	if len(i.Displaced) != 2 || i.Displaced["Phone"].TrackID != "upper" || i.Displaced["phone"].TrackID != "lower" {
		t.Fatalf("displaced players: %+v", i.Displaced)
	}

	h.advance(1)
	h.must(h.play("paused", "laptop", "current"))
	h.drain()
	if h.intentRecord().Playing || len(h.remote.visible) != 0 {
		t.Fatal("pause did not clear the current card")
	}
}

func TestCutover_RejectsDuplicateIntentKeys(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.advance(1)
	h.must(h.play("starting", "Phone", "upper"))
	h.advance(1)
	h.must(h.play("starting", "laptop", "current"))
	h.drain()
	key := IntentPrefix + "u"
	saved := string(h.store.rows[key])
	h.advance(1)
	for _, b := range []string{
		strings.Replace(saved, `"Displaced":{`, `"Displaced":{"Phone":{},`, 1),
		strings.Replace(saved, `"TrackID":"upper"`, `"TrackID":"upper","trackid":"other"`, 1),
	} {
		if b == saved {
			t.Fatal("duplicate fixture did not change intent")
		}
		h.must(h.store.Set(key, []byte(b)))
		if err := h.play("paused", "laptop", "current"); err == nil || len(h.pending) != 0 {
			t.Fatalf("duplicate intent key accepted: pending=%d err=%v", len(h.pending), err)
		}
	}
}

func TestCutover_ScanSavesFailedVisit(t *testing.T) {
	h := newCutover(t)
	for _, key := range []string{
		"token:a", OwnerPrefix + "b", IntentPrefix + "c", "playback:d", "presence:e",
		"token:f", "token:g", "token:h", "token:i", "token:j",
	} {
		h.store.rows[key] = []byte("{}")
	}
	h.ArtPolicy = func() art.Policy {
		h.now = h.now.Add(2 * scanBudget)
		return ""
	}
	busy := errors.New("lane busy")
	h.Enqueue = func(queue string, payload []byte) (string, error) {
		if string(payload) == "a" {
			h.now = h.now.Add(scanBudget)
			return "", busy
		}
		return h.enqueue(queue, payload)
	}
	h.must(h.Start())
	if err := h.step(); !errors.Is(err, busy) || len(h.pending) != 0 {
		t.Fatalf("first scan page: pending=%v err=%v", h.pending, err)
	}
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.must(h.step())
	var woke []string
	for _, task := range h.pending {
		woke = append(woke, task.payload)
	}
	if !slices.Equal(woke, []string{"b", "c", "d", "e", "f", "g", "h", "i"}) {
		t.Fatalf("wakes after failed visit: %v", woke)
	}
}

func TestCutover_GrantLostDuringRenewal(t *testing.T) {
	h := newCutover(t)
	h.Refresh = refreshFunc(func(_, seed string) (string, string, int64, error) {
		h.granted = false
		return "bearer", "rotated-" + seed, 7200, nil
	})
	h.must(h.Start())
	h.advance(1)
	h.must(h.play("playing", "phone", "one"))
	h.drain()
	if h.ownerRecord().Active.Login.Refresh != "rotated-seed" || len(h.remote.history) != 0 {
		t.Fatal("lost the rotation or used it after grant loss")
	}
}

func TestCutover_OwnerReadFailureKeepsRotation(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.advance(1)
	h.must(h.play("playing", "phone", "one"))
	h.drain()
	h.show("card-1", "one")
	key := OwnerPrefix + "u"
	saved := bytes.Clone(h.store.rows[key])
	h.advance(7200)
	h.store.failGet = key
	h.must(h.play("playing", "phone", "two"))
	if err := h.step(); !errors.Is(err, errStore) || !bytes.Equal(saved, h.store.rows[key]) ||
		len(h.remote.history) != 1 || h.renewals != 1 {
		t.Fatalf("failed owner read: requests=%d renewals=%d err=%v", len(h.remote.history), h.renewals, err)
	}

	h.store.failGet = ""
	h.Refresh = refreshFunc(func(app, token string) (string, string, int64, error) {
		if app != "app" || token != "rotated-seed" {
			return "", "", 0, auth.ErrInvalidGrant
		}
		return "next-bearer", "next-rotation", 7200, nil
	})
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.drain()
	c := h.remote.visible["card-1"]
	s := h.ownerRecord().Active
	if len(h.remote.history) != 2 || len(h.remote.visible) != 1 || c.op != update ||
		c.bearer != "next-bearer" || c.card.Details != "two" || s == nil || s.Handle != "card-1" || s.Login.Refresh != "next-rotation" {
		t.Fatal("recovery did not use the stored login and handle")
	}
}

func TestCutover_KeepaliveUpdatesCurrentCardWhenDue(t *testing.T) {
	h := newCutover(t)
	h.must(h.Start())
	h.advance(1)
	report := cutoverReport("playing", "phone", "long")
	report.Track.DurationMs = 3_600_000
	h.must(h.PlaybackReport("u", h.now.Unix(), report))
	h.drain()
	h.show("card-1", "long")
	first := h.remote.history[0].card

	h.now = h.now.Add(15*time.Minute - time.Millisecond)
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.drain()
	if len(h.remote.history) != 1 {
		t.Fatalf("early keepalive: requests=%d", len(h.remote.history))
	}
	h.now = h.now.Add(time.Millisecond)
	h.must(h.Tick(ScheduleID, h.scheduled, true))
	h.drain()
	h.show("card-1", "long")
	c := h.remote.visible["card-1"]
	if len(h.remote.history) != 2 || c.op != update || c.card.Start != first.Start || c.card.End != first.End || h.renewals != 1 {
		t.Fatalf("due keepalive: op=%q requests=%d renewals=%d", c.op, len(h.remote.history), h.renewals)
	}
}

type cutoverGetter func(string) ([]byte, int, error)

func (f cutoverGetter) Get(url string) ([]byte, int, error) { return f(url) }

func TestCutover_ArtFinishesAfterPause(t *testing.T) {
	h := newCutover(t)
	h.policy = art.ConfiguredPolicy(`["itunes"]`, true)
	h.ArtGetter = cutoverGetter(func(string) ([]byte, int, error) {
		h.advance(1)
		h.must(h.play("paused", "phone", "one"))
		return []byte(`{"results":[{"artistName":"Artist","collectionName":"Album","artworkUrl100":"https://example.invalid/cover"}]}`), 200, nil
	})
	h.must(h.Start())
	h.drain()
	h.advance(1)
	h.must(h.play("playing", "phone", "one"))
	// the card has to be up by the time the lookup delivers its pause
	h.must(h.step())
	h.must(h.step())
	if h.store.artTTL != 0 || h.renewals != 1 || len(h.remote.history) != 1 || len(h.pending) != 1 {
		t.Fatal("late art wrote a memo or spent publisher work")
	}
	h.drain()
	if len(h.remote.visible) != 0 || h.ownerRecord().Active.Handle != "" {
		t.Fatal("pause left the card up")
	}
}

func TestCutover_ArtMemoWakesPublisher(t *testing.T) {
	h := newCutover(t)
	h.policy = art.ConfiguredPolicy(`["coverartarchive"]`, true)
	h.must(h.Start())
	h.drain()
	h.advance(1)
	report := cutoverReport("playing", "phone", "one")
	report.Track.RGID = "fixture-release"
	h.must(h.PlaybackReport("u", h.now.Unix(), report))
	h.drain()
	h.show("card-1", "one")
	const cover = "https://coverartarchive.org/release-group/fixture-release/front"
	if h.store.artTTL != 60 || h.renewals != 1 || len(h.remote.history) != 2 ||
		h.remote.visible["card-1"].card.LargeImage != cover || h.ownerRecord().Active.LastCard.LargeImage != cover {
		t.Fatal("memo missed its deadline or bypassed the publisher")
	}
}

func TestCutover_InterruptedImportDoesNotReplay(t *testing.T) {
	h := newCutover(t)
	h.store.rows = legacyFixture(t).rows
	h.store.failDelete = "playback:u"
	h.remote.visible["old-handle"] = cardCall{bearer: "prior", card: Activity{Details: "old"}}
	h.must(h.Start())
	h.must(h.step())
	if err := h.step(); !errors.Is(err, errStore) || len(h.remote.history) != 0 {
		t.Fatalf("interrupted import spent a request: %v", err)
	}
	if o := h.ownerRecord(); o.LegacyClean || o.Active.Login.Refresh != "rotated" {
		t.Fatal("interrupted import lost its destination record")
	}
	h.store.failDelete, h.queues = "", nil
	h.advance(1)
	h.must(h.Start())
	h.drain()
	o := h.ownerRecord()
	if !o.LegacyClean || len(h.remote.visible) != 0 || o.Active.Handle != "" ||
		o.Active.Login.Refresh != "rotated" || len(h.remote.history) != 1 ||
		h.remote.history[0].op != remove || h.remote.history[0].bearer != "prior" {
		t.Fatal("import replayed a song or cleared under the wrong account")
	}
}
