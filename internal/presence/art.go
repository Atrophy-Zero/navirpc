package presence

import "time"

type ArtKey struct {
	Epoch, TrackID, Policy string
}

type ArtPlay struct {
	Key     ArtKey
	Track   Track
	untilMs int64
}

type ArtMemo struct {
	Key     ArtKey
	Image   string
	UntilMs int64
}

func CurrentArtPlay(intent Intent, epoch, policy string, nowMs int64) (ArtPlay, bool) {
	r := intent.Report
	if policy == "" || epoch == "" || intent.Epoch != epoch || !intent.Playing ||
		r.TrackID == "" || r.AtMs > nowMs {
		return ArtPlay{}, false
	}
	_, _, until, ok := playClock(r)
	if !ok || nowMs >= until {
		return ArtPlay{}, false
	}
	return ArtPlay{Key: ArtKey{Epoch: epoch, TrackID: r.TrackID, Policy: policy}, Track: r.Track, untilMs: until}, true
}

func (m ArtMemo) ImageFor(play ArtPlay, nowMs int64) (string, bool) {
	if play.Key == (ArtKey{}) || m.Key != play.Key || nowMs >= min(m.UntilMs, play.untilMs) {
		return "", false
	}
	return m.Image, true
}

type ArtWorker struct {
	Epoch       string
	Now         func() time.Time
	ReadCurrent func(user string) (Intent, string, error)
	ReadMemo    func(user string) (ArtMemo, bool, error)
	Resolve     func(ArtPlay) (string, error)
	SaveMemo    func(user string, memo ArtMemo, ttlSeconds int64) error
	Enqueue     func(user string) error
}

func (w ArtWorker) Wake(user string) error {
	if _, err := ListenerKey(ArtPrefix, user); err != nil {
		return err
	}
	memo, found, err := w.ReadMemo(user)
	if err != nil {
		return err
	}
	intent, policy, err := w.ReadCurrent(user)
	if err != nil {
		return err
	}
	now := w.Now().UnixMilli()
	play, ok := CurrentArtPlay(intent, w.Epoch, policy, now)
	if !ok {
		return nil
	}
	if _, hit := memo.ImageFor(play, now); found && hit {
		return nil
	}
	image, err := w.Resolve(play)
	if err != nil {
		return err
	}

	// a slow lookup doesnt get to pick which song is still playing
	intent, policy, err = w.ReadCurrent(user)
	if err != nil {
		return err
	}
	now = w.Now().UnixMilli()
	current, ok := CurrentArtPlay(intent, w.Epoch, policy, now)
	if !ok || current.Key != play.Key {
		return nil
	}
	ttl := (current.untilMs-now-1)/1000 + 1
	result := ArtMemo{Key: play.Key, Image: image, UntilMs: current.untilMs}
	if err := w.SaveMemo(user, result, ttl); err != nil {
		return err
	}
	if image == "" {
		return nil
	}
	return w.Enqueue(user)
}
