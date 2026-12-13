package presence

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	publishHintPrefix  = "v2:a:"
	publishAlarmPrefix = "publish-ready:"
	publishAlarmTag    = byte(0xff)
)

type publishWakeHint struct {
	Epoch, ID           string
	DueMs, ArmedUntilMs int64
}

type publishAlarmPayload struct{ Epoch, User, ID string }

func publishAlarmID(id string) bool {
	suffix, ok := strings.CutPrefix(id, publishAlarmPrefix)
	return ok && suffix != ""
}

func publishAlarmDelay(now, at int64) (int32, bool) {
	if now <= 0 || at <= now {
		return 0, false
	}
	seconds := (at-now-1)/1_000 + 1
	if seconds > math.MaxInt32 {
		return 0, false
	}
	return int32(seconds), true
}

func (r Runtime) loadPublishHint(key string) (publishWakeHint, bool, error) {
	var hint publishWakeHint
	found, err := (runtimeStore{r.KV}).read(key, &hint, "Epoch", "ID", "DueMs", "ArmedUntilMs")
	if err != nil {
		return hint, false, fmt.Errorf("read publish alarm: %w", err)
	}
	if found && (hint.Epoch == "" || !publishAlarmID(hint.ID) || hint.DueMs <= 0 || hint.ArmedUntilMs < hint.DueMs) {
		return hint, false, errors.New("invalid publish alarm")
	}
	return hint, found, nil
}

func (r Runtime) armPublishWake(user, epoch string, atMs int64) error {
	key, err := ListenerKey(publishHintPrefix, user)
	if err != nil {
		return err
	}
	hint, found, err := r.loadPublishHint(key)
	if err != nil {
		return err
	}
	ok, err := r.ready(epoch)
	if err != nil || !ok {
		return err
	}
	now := r.Now().UnixMilli()
	if atMs <= now {
		return r.wakeUser(epoch, user, "v2:w:o:")
	}
	if found && hint.Epoch == epoch && now < hint.ArmedUntilMs {
		if hint.DueMs <= atMs {
			return nil
		}
		if err := r.CancelSchedule(hint.ID); err != nil {
			return fmt.Errorf("cancel publish alarm: %w", err)
		}
		ok, err := r.ready(epoch)
		if err != nil || !ok {
			return err
		}
		if err := r.KV.Delete(key); err != nil {
			return fmt.Errorf("drop cancelled publish alarm: %w", err)
		}
	}
	ok, err = r.ready(epoch)
	if err != nil || !ok {
		return err
	}
	now = r.Now().UnixMilli()
	if atMs <= now {
		return r.wakeUser(epoch, user, "v2:w:o:")
	}
	seconds, ok := publishAlarmDelay(now, atMs)
	if !ok {
		return nil
	}
	payload, err := json.Marshal(stopWake{Epoch: epoch, User: user})
	if err != nil {
		return err
	}
	id := publishAlarmPrefix + rand.Text()
	if err := r.ScheduleOnce(seconds, string(payload), id); err != nil {
		return fmt.Errorf("schedule publish alarm: %w", err)
	}
	hint = publishWakeHint{Epoch: epoch, ID: id, DueMs: atMs, ArmedUntilMs: addMs(r.Now().UnixMilli(), int64(seconds)*1_000)}
	ok, err = r.ready(epoch)
	if err != nil || !ok {
		return err
	}
	b, err := json.Marshal(hint)
	if err == nil {
		err = r.KV.SetWithTTL(key, b, int64(seconds)+15)
	}
	if err != nil {
		saveErr := fmt.Errorf("save publish alarm: %w", err)
		if ok, err := r.ready(epoch); err != nil || !ok {
			return errors.Join(saveErr, err)
		}
		return errors.Join(saveErr, r.CancelSchedule(id))
	}
	return nil
}

func (r Runtime) enqueuePublishAlarm(id, payload string) error {
	var wake stopWake
	if err := decodeRecord([]byte(payload), &wake, "Epoch", "User"); err != nil {
		return err
	}
	if !publishAlarmID(id) || wake.Epoch == "" {
		return errors.New("invalid publish alarm")
	}
	if _, err := ListenerKey(publishHintPrefix, wake.User); err != nil {
		return err
	}
	ok, err := r.ready(wake.Epoch)
	if err != nil || !ok {
		return err
	}
	b, err := json.Marshal(publishAlarmPayload{Epoch: wake.Epoch, User: wake.User, ID: id})
	if err != nil {
		return err
	}
	if _, err := r.Enqueue(publishLane(wake.User), append([]byte{publishAlarmTag}, b...)); err != nil {
		return fmt.Errorf("enqueue publish alarm: %w", err)
	}
	return nil
}

func (r Runtime) runOwnerAlarm(user, epoch, id string) error {
	key, err := ListenerKey(publishHintPrefix, user)
	if err != nil {
		return err
	}
	hint, found, hintErr := r.loadPublishHint(key)
	if found && hint.Epoch == epoch && hint.ID == id {
		ok, err := r.ready(epoch)
		if err != nil || !ok {
			return err
		}
		hintErr = r.KV.Delete(key)
	}
	return errors.Join(hintErr, r.runOwner(user, epoch))
}
