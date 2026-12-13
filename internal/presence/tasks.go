package presence

import (
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"atrophy/navirpc/internal/auth"
)

const (
	publishLanes = 2
	scanQueue    = "scan"
	artQueue     = "art"
	scanPayload  = "tick"
	scanPage     = 8
	scanBudget   = 100 * time.Millisecond
)

func laneName(lane uint32) string {
	return "publish-" + strconv.FormatUint(uint64(lane), 10)
}

func publishLane(user string) string {
	h := fnv.New32a()
	h.Write([]byte(user))
	return laneName(h.Sum32() % publishLanes)
}

func (r Runtime) Execute(queue string, payload []byte) error {
	if len(payload) != 0 && payload[0] == publishAlarmTag {
		var alarm publishAlarmPayload
		if err := decodeRecord(payload[1:], &alarm, "Epoch", "User", "ID"); err != nil {
			return err
		}
		if _, err := ListenerKey(publishHintPrefix, alarm.User); err != nil {
			return err
		}
		if queue != publishLane(alarm.User) || alarm.Epoch == "" || !publishAlarmID(alarm.ID) {
			return errors.New("invalid publish alarm task")
		}
		ok, err := r.ready(alarm.Epoch)
		if err != nil || !ok {
			return err
		}
		return r.runOwnerAlarm(alarm.User, alarm.Epoch, alarm.ID)
	}
	user := string(payload)
	switch queue {
	case scanQueue:
		if user != scanPayload {
			return errors.New("invalid scan payload")
		}
	default:
		if _, err := ListenerKey(IntentPrefix, user); err != nil {
			return err
		}
		if queue != artQueue && queue != publishLane(user) {
			return errors.New("task on wrong listener queue")
		}
	}

	start := r.Now()
	l, found, err := (runtimeStore{r.KV}).load()
	if err != nil || !found || !l.Ready {
		return err
	}
	switch queue {
	case scanQueue:
		return r.scan(l.Epoch, start)
	case artQueue:
		if err := r.runArt(user, l.Epoch); err != nil {
			return fmt.Errorf("art for %q: %w", user, err)
		}
		return nil
	default:
		return r.runOwner(user, l.Epoch)
	}
}

type taskHint struct {
	Epoch, Queue, ID string
}

func (r Runtime) wakeUser(epoch, user, producer string) error {
	return r.wake(epoch, producer+user, publishLane(user), user)
}

func (r Runtime) wake(epoch, key, queue, payload string) error {
	s := runtimeStore{r.KV}
	var hint taskHint
	found, readErr := s.read(key, &hint, "Epoch", "Queue", "ID")
	if found && hint.Epoch == epoch && hint.Queue == queue && hint.ID != "" {
		if WakeCovered(r.TaskStatus(hint.ID)) {
			return nil
		}
	}
	id, err := r.Enqueue(queue, []byte(payload))
	if err != nil {
		return fmt.Errorf("enqueue %s: %w", queue, err)
	}
	if err := s.save(key, taskHint{Epoch: epoch, Queue: queue, ID: id}); err != nil {
		return fmt.Errorf("save %s wake hint: %w", queue, err)
	}
	if readErr != nil {
		return fmt.Errorf("read %s wake hint: %w", queue, readErr)
	}
	return nil
}

func (r Runtime) wakeReportArt(user, epoch string, i Intent) error {
	c := r.artConfig()
	p := c.play(i, epoch, 0, r.Now().UnixMilli())
	if p.stamp.PlaySeq == 0 {
		return nil
	}
	rec, _, err := (runtimeStore{r.KV}).LoadOwner(user)
	if err != nil {
		return err
	}
	if rec.Active != nil {
		p.stamp.Revision = rec.Active.Revision
		p.lastCard = rec.Active.LastCard
	}
	return r.wakeArt(user, epoch, "v2:w:ra:", c, p)
}

func (r Runtime) wakeArt(user, epoch, producer string, c artConfig, p artPlay) error {
	if p.stamp.PlaySeq == 0 {
		return nil
	}
	_, _, plan, err := r.planArt(user, c, p)
	if err != nil || (plan.LookupIndex < 0 && !p.hasCoverChange(plan)) {
		return err
	}
	return r.wake(epoch, producer+user, artQueue, user)
}

func (r Runtime) wakeScanArt(user, epoch string, c artConfig, binding auth.Binding) error {
	s := runtimeStore{r.KV}
	i, _, err := s.intent(user)
	if err != nil {
		return err
	}
	play := c.play(i, epoch, 0, r.Now().UnixMilli())
	if play.stamp.PlaySeq == 0 {
		return nil
	}
	rec, _, err := s.LoadOwner(user)
	if err != nil || rec.Active == nil || rec.Active.Login.Dead {
		return err
	}
	granted, err := r.HasGrant(user)
	in := ownerInputs{binding: binding, hasBinding: true, granted: granted, intent: i, intentOK: true}
	if err != nil || r.Now().UnixMilli() >= play.until || !rec.allowsPlay(rec.Active, in) {
		return err
	}
	play.stamp.Revision = rec.Active.Revision
	play.lastCard = rec.Active.LastCard
	return r.wakeArt(user, epoch, "v2:w:m:", c, play)
}

type scanCursor struct {
	After string
}

func (r Runtime) scan(epoch string, start time.Time) error {
	s := runtimeStore{r.KV}
	var cursor scanCursor
	if _, err := s.read(ScanKey, &cursor, "After"); err != nil {
		return fmt.Errorf("read scan cursor: %w", err)
	}
	bindings, bindingsErr := r.ReadBindings()
	var names []string
	for user := range bindings.Members {
		names = append(names, user)
	}
	var errs []error
	errs = append(errs, bindingsErr)
	for _, prefix := range []string{IntentPrefix, OwnerPrefix, "token:", "playback:", "presence:"} {
		keys, err := s.List(prefix)
		if err != nil {
			errs = append(errs, fmt.Errorf("list %s listeners: %w", prefix, err))
			continue
		}
		for _, k := range keys {
			if user, ok := strings.CutPrefix(k, prefix); ok {
				names = append(names, user)
			}
		}
	}

	c := r.artConfig()
	var visitsAt time.Time
	after, err := ScanUsers(names, cursor.After, scanPage, func() bool {
		now := r.Now()
		if visitsAt.IsZero() {
			visitsAt = now
		}
		// a slow host call can eat the budget regardless
		return now.Sub(visitsAt) < scanBudget
	}, func(user string) error {
		if _, err := ListenerKey(IntentPrefix, user); err != nil {
			return err
		}
		ok, err := r.ready(epoch)
		if err != nil || !ok {
			return err
		}
		wakeErr := r.wakeUser(epoch, user, "v2:w:s:")
		if b, active := bindings.Active[user]; bindingsErr == nil && active && c.policyID != "" {
			return errors.Join(wakeErr, r.wakeScanArt(user, epoch, c, b))
		}
		return wakeErr
	})
	if r.ScanTiming != nil {
		end := r.Now()
		if visitsAt.IsZero() {
			visitsAt = end
		}
		r.ScanTiming(visitsAt.Sub(start), end.Sub(visitsAt))
	}
	errs = append(errs, err)
	if after != cursor.After {
		ok, err := r.ready(epoch)
		errs = append(errs, err)
		if ok && err == nil {
			if err := s.save(ScanKey, scanCursor{After: after}); err != nil {
				errs = append(errs, fmt.Errorf("save scan cursor: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}
