package presence

import (
	"errors"
	"math"
	"reflect"
	"slices"
)

const seekToleranceMs = 3000

type mutation struct {
	rev       uint64
	op        string
	epoch     string
	seq       uint64
	expiresMs int64
	desired   Desired
	look      Look
	art       artSelection
}

func (m mutation) same(next mutation) bool {
	return m.rev == next.rev && m.op == next.op && m.epoch == next.epoch &&
		m.seq == next.seq && m.expiresMs == next.expiresMs && reflect.DeepEqual(m.desired.Act, next.desired.Act)
}

func (o *Owner) choose(user string, r *OwnerRecord, in ownerInputs, now int64) (mutation, error) {
	var active mutation
	var err error
	if r.Active != nil {
		active, err = o.workFor(user, r, r.Active.Revision, in, now)
	}
	if active.op == remove {
		return active, err
	}
	if active.op == "" || r.CleanupTurn {
		if rev := r.nextRetirement(now); rev != 0 {
			return mutation{rev: rev, op: remove}, err
		}
	}
	return active, err
}

func (r *OwnerRecord) nextRetirement(now int64) uint64 {
	var first, next uint64
	for _, s := range r.Retiring {
		if s.Handle == "" || !r.due(&s, remove, now) {
			continue
		}
		if first == 0 || s.Revision < first {
			first = s.Revision
		}
		if s.Revision > r.LastCleanup && (next == 0 || s.Revision < next) {
			next = s.Revision
		}
	}
	if next != 0 {
		return next
	}
	return first
}

func (r *OwnerRecord) due(s *BindingSession, op string, now int64) bool {
	if s.Pending != "" || s.Login.Dead || s.Login.Refresh == "" || now <= 0 || now < r.RateUntilMs {
		return false
	}
	if now < s.WaitUntilMs && (op != remove || s.WaitOp == remove || s.WaitOp == "") {
		return false
	}
	limit := rateMax
	if op == remove {
		limit = rateBucket
	}
	n := 0
	for _, at := range r.AttemptMs {
		if at >= now-rateWindowMs {
			n++
		}
	}
	return n < limit
}

func (o *Owner) workFor(user string, r *OwnerRecord, rev uint64, in ownerInputs, now int64) (mutation, error) {
	m := r.action(rev, in, now)
	if m.expiresMs == 0 || o.readArt == nil {
		return r.render(m, in, artSelection{}, now), nil
	}
	art, err := o.readArt(user, in.intent, rev)
	now = o.Now().UnixMilli()
	return r.render(r.action(rev, in, now), in, art, now), err
}

func (r *OwnerRecord) action(rev uint64, in ownerInputs, now int64) mutation {
	s, active := r.session(rev)
	if s == nil {
		return mutation{}
	}
	matches := in.hasBinding && in.binding.Matches(s.Login)
	i := in.intent
	_, _, expires, validClock := playClock(i.Report)
	stop := in.intentOK && ((!i.Playing && now >= i.StopUntilMs) || (validClock && now >= expires))
	if !active || s.NeedsClear || in.absent || (in.hasBinding && !matches) || in.grantRemoved || stop {
		if s.Handle != "" && r.due(s, remove, now) {
			return mutation{rev: rev, op: remove}
		}
		return mutation{}
	}
	if !validClock || i.Report.AtMs > now || !r.allowsPlay(s, in) {
		return mutation{}
	}
	op := create
	if s.Handle != "" {
		op = update
	}
	if op == update && i.Burst.Binding == s.Identity && now < i.Burst.UntilMs {
		return mutation{}
	}
	if !r.due(s, op, now) {
		return mutation{}
	}
	return mutation{rev: rev, op: op, epoch: i.Epoch, seq: i.Seq, expiresMs: expires}
}

func (r *OwnerRecord) allowsPlay(s *BindingSession, in ownerInputs) bool {
	i := in.intent
	return !s.NeedsClear && in.hasBinding && in.binding.Matches(s.Login) && in.granted &&
		in.intentOK && i.Playing && !r.bindingHeld(in.binding) &&
		(r.RemovedEpoch != i.Epoch || i.Seq > r.RemovedSeq)
}

func (r *OwnerRecord) render(m mutation, in ownerInputs, art artSelection, now int64) mutation {
	if m.expiresMs == 0 {
		return m
	}
	s, _ := r.session(m.rev)
	look, valid := ParseLook(in.binding.Config)
	if !valid && r.LastGoodLook != nil {
		look = *r.LastGoodLook
	}
	m.look, m.art = look, art
	report := in.intent.Report
	start, end, _, _ := playClock(report)
	card := RenderCard(report.Track, look.Prefs(), start, end, art.image)
	if sameCard(s.RejectedCard, card) ||
		(sameCard(s.LastCard, card) && now-s.LastSuccessMs < keepaliveMs) {
		return mutation{}
	}
	m.desired = Desired{Kind: "play", Act: card}
	return m
}

func sameCard(prev *Activity, card Activity) bool {
	if prev == nil || !nearTimestamp(prev.Start, card.Start) || !nearTimestamp(prev.End, card.End) ||
		!slices.Equal(prev.Buttons, card.Buttons) {
		return false
	}
	old := *prev
	old.Start, old.End, old.Buttons = card.Start, card.End, card.Buttons
	return reflect.DeepEqual(old, card)
}

func nearTimestamp(a, b int64) bool {
	if a == 0 || b == 0 {
		return a == b
	}
	return uint64(max(a, b))-uint64(min(a, b)) <= seekToleranceMs
}

func (s *BindingSession) dropHandle() {
	s.Handle, s.Pending = "", ""
	s.NeedsClear, s.HoldReported = false, false
	s.LastCard, s.RejectedCard = nil, nil
	s.LastSuccessMs = 0
}

func (s *BindingSession) backOff(now int64, op string) {
	s.Failures = min(s.Failures, 7) + 1
	s.WaitUntilMs, s.WaitOp = addMs(now, backoffMs(s.Failures)), op
}

func (r *OwnerRecord) finish(s *BindingSession, work mutation, handle string, err error, now int64) bool {
	if err == nil {
		s.Pending, s.HoldReported = "", false
		s.WaitUntilMs, s.WaitOp, s.Failures, s.TriedRecovery = 0, "", 0, false
		if work.op == remove {
			s.dropHandle()
		} else {
			s.Handle, s.LastSuccessMs = handle, now
			s.LastCard, s.RejectedCard = &work.desired.Act, nil
			r.LastGoodLook = &work.look
		}
		return false
	}
	e, ok := errors.AsType[*SessionError](err)
	if !ok || e.Op != work.op {
		s.HoldReported = true
		return false
	}
	switch e.Kind {
	case NotSent, Throttled, BearerRejected, CardRejected:
		s.Pending, s.HoldReported = "", false
	default:
		// dont take another swing at the request, discord might still be finishing the first one
		s.HoldReported = true
		return false
	}
	switch e.Kind {
	case NotSent:
		s.backOff(now, work.op)
	case Throttled:
		wait := e.WaitMs
		if wait <= 0 {
			wait = 2000
		}
		r.RateUntilMs = max(r.RateUntilMs, addMs(now, wait))
	case BearerRejected:
		id := identify(s.Login.Access, "")
		if !slices.Contains(s.RejectedBearers, id) {
			s.RejectedBearers = append(s.RejectedBearers, id)
		}
		s.Login.Access, s.Login.ExpiresAt = "", 0
		s.RenewalTried = true
		if !s.TriedRecovery {
			s.TriedRecovery = true
			return true
		}
		s.backOff(now, "")
	case CardRejected:
		s.RejectedCard = &work.desired.Act
	}
	return false
}

func addMs(now, delta int64) int64 {
	if delta > 0 && now > math.MaxInt64-delta {
		return math.MaxInt64
	}
	return now + delta
}
