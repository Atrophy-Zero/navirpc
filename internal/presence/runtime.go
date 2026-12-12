package presence

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"time"

	"atrophy/navirpc/internal/art"
	"atrophy/navirpc/internal/auth"
)

const (
	TickCron   = "@every 15s"
	ScheduleID = "keepalive"
)

type Runtime struct {
	KV           KV
	Now          func() time.Time
	ReadBindings func() (auth.Bindings, error)
	HasGrant     func(string) (bool, error)
	Refresh      auth.Refresher
	Publisher    Publisher
	ArtPolicy    func() art.Policy
	ArtGetter    art.Getter
	Schedule     func(cron, payload, id string) error
	CreateQueue  func(name string) error
	Enqueue      func(queue string, payload []byte) (string, error)
	TaskStatus   func(id string) (string, error)
	ScanTiming   func(setup, visits time.Duration)
}

func (r Runtime) Start() error {
	s := runtimeStore{r.KV}
	load := LoadState{Version: OwnerVersion, Epoch: rand.Text(), StartedMs: r.Now().UnixMilli()}
	if err := s.save(LoadKey, load); err != nil {
		return fmt.Errorf("save load fence: %w", err)
	}
	if err := r.Schedule(TickCron, load.Epoch, ScheduleID); err != nil {
		return fmt.Errorf("register maintenance: %w", err)
	}
	queues := make([]string, 0, publishLanes+2)
	for lane := range uint32(publishLanes) {
		queues = append(queues, laneName(lane))
	}
	for _, queue := range append(queues, scanQueue, artQueue) {
		if err := r.CreateQueue(queue); err != nil {
			return fmt.Errorf("register %s queue: %w", queue, err)
		}
	}
	// reports may already be sitting under this epoch
	load.Ready = true
	if err := s.save(LoadKey, load); err != nil {
		return fmt.Errorf("make load ready: %w", err)
	}
	_, err := r.Enqueue(scanQueue, []byte(scanPayload))
	if err != nil {
		return fmt.Errorf("wake startup scan: %w", err)
	}
	return nil
}

func (r Runtime) Authorized(user string) (bool, error) {
	if _, err := ListenerKey(IntentPrefix, user); err != nil {
		return false, err
	}
	bindings, err := r.ReadBindings()
	if err != nil {
		return false, err
	}
	if _, active := bindings.Active[user]; !active {
		return false, nil
	}
	return r.HasGrant(user)
}

func (r Runtime) PlaybackReport(user string, sourceSecond int64, report Report) error {
	s := runtimeStore{r.KV}
	load, found, err := s.load()
	if err != nil || !found {
		return err
	}
	// the host only gives us whole seconds, a report in the fence second could be from either load
	if sourceSecond <= load.StartedMs/1000 || sourceSecond > min(r.Now().Unix(), math.MaxInt64/1000) {
		return nil
	}
	allowed, err := r.Authorized(user)
	if err != nil || !allowed {
		return err
	}
	cur, _, err := s.intent(user)
	if err != nil {
		return fmt.Errorf("read playback intent: %w", err)
	}
	report.AtMs = sourceSecond * 1000
	next, changed := ApplyReport(cur, report, load.Epoch)
	if !changed {
		return nil
	}
	beforeSave, found, err := s.load()
	if err != nil || !found || beforeSave.Epoch != load.Epoch {
		return err
	}
	key, err := ListenerKey(IntentPrefix, user)
	if err != nil {
		return err
	}
	if err := s.save(key, next); err != nil {
		return fmt.Errorf("save playback intent: %w", err)
	}
	if next.Seq == 0 || (next.Epoch == cur.Epoch && next.Seq == cur.Seq) {
		return nil
	}
	// the startup scan could have passed this listener while the intent write was still in flight
	ready, err := r.ready(load.Epoch)
	if err != nil || !ready {
		return err
	}
	// a pending wake can start as soon as we look, the intent has to be saved first
	wakeErr := r.wakeUser(load.Epoch, user, "v2:w:r:")
	if next.Playing {
		return errors.Join(wakeErr, r.wakeArt(user, load.Epoch, "v2:w:ra:", next, r.ArtPolicy()))
	}
	return wakeErr
}

func (r Runtime) Tick(id, epoch string, recurring bool) error {
	if id != ScheduleID || !recurring || epoch == "" {
		return nil
	}
	ok, err := r.ready(epoch)
	if err != nil || !ok {
		return err
	}
	return r.wake(epoch, "v2:w:t", scanQueue, scanPayload)
}

func (r Runtime) ready(epoch string) (bool, error) {
	l, found, err := (runtimeStore{r.KV}).load()
	return found && l.Ready && l.Epoch == epoch, err
}

func (r Runtime) runOwner(user, epoch string) error {
	s := runtimeStore{r.KV}
	owner := Owner{
		Store: s, Now: r.Now, Epoch: epoch,
		ReadLoad: s.load, ReadIntent: s.intent, ReadBindings: r.ReadBindings, HasGrant: r.HasGrant,
		ReadArt: func(user string, intent Intent) (string, error) {
			image, _, err := r.cachedArt(user, epoch, intent, r.ArtPolicy())
			return image, err
		},
		Refresh: r.Refresh, Publisher: r.Publisher,
		Enqueue: func(user string) error { return r.wakeUser(epoch, user, "v2:w:o:") },
	}
	if err := owner.Wake(user); err != nil {
		return fmt.Errorf("listener %q: %w", user, err)
	}
	return nil
}

func (r Runtime) cachedArt(user, epoch string, intent Intent, policy art.Policy) (string, bool, error) {
	play, ok := CurrentArtPlay(intent, epoch, string(policy), r.Now().UnixMilli())
	if !ok {
		return "", true, nil
	}
	m, found, err := (runtimeStore{r.KV}).art(user)
	if err != nil || !found {
		return "", false, err
	}
	image, hit := m.ImageFor(play, r.Now().UnixMilli())
	return image, hit, nil
}

func (r Runtime) runArt(user, epoch string) error {
	s := runtimeStore{r.KV}
	w := ArtWorker{
		Epoch: epoch, Now: r.Now, ReadMemo: s.art,
		ReadCurrent: func(user string) (Intent, string, error) {
			ok, err := r.ready(epoch)
			if err != nil || !ok {
				return Intent{}, "", err
			}
			policy := r.ArtPolicy()
			if policy == "" {
				return Intent{}, "", nil
			}
			ok, err = r.Authorized(user)
			if err != nil || !ok {
				return Intent{}, "", err
			}
			i, _, err := s.intent(user)
			return i, string(policy), err
		},
		Resolve: func(p ArtPlay) (string, error) {
			t := p.Track
			return art.Policy(p.Key.Policy).Resolve(art.Meta{
				RGID: t.RGID, AlbumID: t.AlbumID, Artist: t.Artist, Album: t.Album,
			}, r.ArtGetter), nil
		},
		SaveMemo: func(user string, memo ArtMemo, ttl int64) error {
			ok, err := r.ready(epoch)
			if err != nil || !ok {
				return err
			}
			return s.saveArt(user, memo, ttl)
		},
		Enqueue: func(user string) error {
			ok, err := r.ready(epoch)
			if err != nil || !ok {
				return err
			}
			return r.wakeUser(epoch, user, "v2:w:a:")
		},
	}
	if err := w.Wake(user); err != nil {
		return fmt.Errorf("art for %q: %w", user, err)
	}
	return nil
}
