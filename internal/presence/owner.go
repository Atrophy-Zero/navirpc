package presence

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"atrophy/navirpc/internal/auth"
)

type LoadState struct {
	Version   int
	Epoch     string
	StartedMs int64
	Ready     bool
}

type Owner struct {
	Store          OwnerStore
	Now            func() time.Time
	Epoch          string
	ReadLoad       func() (LoadState, bool, error)
	ReadIntent     func(user string) (Intent, bool, error)
	ReadBindings   func() (auth.Bindings, error)
	HasGrant       func(user string) (bool, error)
	readArt        func(user string, intent Intent, revision uint64) (artSelection, error)
	checkArt       func(artGuard) bool
	Refresh        auth.Refresher
	Publisher      Publisher
	Enqueue        func(user string) error
	armPublishWake func(user string, atMs int64) error
}

var errLoadChanged = errors.New("publisher load is no longer ready")

type ownerInputs struct {
	binding      auth.Binding
	hasBinding   bool
	absent       bool
	granted      bool
	grantRemoved bool
	intent       Intent
	intentOK     bool
	err          error
}

func (o *Owner) inputs(user string) ownerInputs {
	bindings, bindingsErr := o.ReadBindings()
	b, active := bindings.Active[user]
	grant, grantErr := o.HasGrant(user)
	intent, found, intentErr := o.ReadIntent(user)
	if found && intentErr == nil && !validIntent(intent) {
		intentErr = errors.New("invalid playback intent")
	}
	if !found || intent.Epoch != o.Epoch || intentErr != nil {
		intent = Intent{}
	}
	return ownerInputs{
		binding: b, hasBinding: active && bindingsErr == nil,
		absent:       !active && bindings.Complete && !bindings.Members[user] && bindingsErr == nil,
		granted:      grant && grantErr == nil,
		grantRemoved: !grant && grantErr == nil,
		intent:       intent,
		intentOK:     intentErr == nil,
		err:          errors.Join(bindingsErr, grantErr, intentErr),
	}
}

func validIntent(i Intent) bool {
	if i.Epoch == "" || i.PlaySeq > i.Seq || i.StopUntilMs < 0 ||
		(i.StopUntilMs != 0 && (i.Report.State != "stopped" || i.Playing || i.Seq == 0)) {
		return false
	}
	if !i.Burst.valid() || (i.Burst.ChangeMs != 0 && (i.Seq == 0 || !i.Playing && i.StopUntilMs == 0)) {
		return false
	}
	for _, mark := range i.Terminals {
		if mark.Player == "" || mark.TrackID == "" || mark.AtMs <= i.Report.AtMs {
			return false
		}
	}
	if i.Seq == 0 {
		return !i.Playing && i.Report == (Report{}) && len(i.Displaced) == 0 && len(i.Terminals) != 0
	}
	if i.Report.Player == "" || i.Report.TrackID == "" || i.Report.AtMs <= 0 {
		return false
	}
	switch i.Report.State {
	case "starting", "playing":
		_, _, _, ok := playClock(i.Report)
		return ok && i.Playing
	case "paused", "stopped", "expired":
		return !i.Playing
	default:
		return false
	}
}

func (o *Owner) ready() (bool, error) {
	l, found, err := o.ReadLoad()
	if err != nil || !found {
		return false, err
	}
	if !l.valid() {
		return false, errors.New("invalid publisher load")
	}
	return l.Ready && l.Epoch == o.Epoch, nil
}

func (o *Owner) fence() error {
	ok, err := o.ready()
	if err != nil {
		return err
	}
	if !ok {
		return errLoadChanged
	}
	return nil
}

type fencedOwnerStore struct {
	OwnerStore
	check func() error
}

func (s fencedOwnerStore) SaveOwner(user string, r OwnerRecord) error {
	if err := s.check(); err != nil {
		return err
	}
	return s.OwnerStore.SaveOwner(user, r)
}

func (s fencedOwnerStore) RemoveLegacy(key string) error {
	if err := s.check(); err != nil {
		return err
	}
	return s.OwnerStore.RemoveLegacy(key)
}

func (o *Owner) Wake(user string) error {
	if _, err := ListenerKey(OwnerPrefix, user); err != nil {
		return err
	}
	ok, err := o.ready()
	if !ok || err != nil {
		return err
	}
	store := fencedOwnerStore{o.Store, o.fence}
	r, importErr := importLegacy(user, store)
	if importErr != nil && !r.LegacyClean {
		return importErr
	}
	in := o.inputs(user)
	now := o.Now().UnixMilli()
	changed, notice := r.reportHolds()
	synced, err := r.syncBinding(in, o.Epoch)
	if err != nil {
		return errors.Join(importErr, in.err, notice, err)
	}
	if changed || synced {
		if err := store.SaveOwner(user, r); err != nil {
			return errors.Join(importErr, in.err, notice, err)
		}
	}
	work, nextAt, artErr := o.choose(user, &r, in, now)
	notice = errors.Join(importErr, in.err, notice, artErr)
	if work.op == "" {
		return errors.Join(notice, o.wakeAt(user, nextAt))
	}
	return errors.Join(notice, o.run(user, store, &r, work, nextAt))
}

func (r *OwnerRecord) session(rev uint64) (*BindingSession, bool) {
	if r.Active != nil && r.Active.Revision == rev {
		return r.Active, true
	}
	for i := range r.Retiring {
		if r.Retiring[i].Revision == rev {
			return &r.Retiring[i], false
		}
	}
	return nil, false
}

func (r *OwnerRecord) reportHolds() (bool, error) {
	var changed bool
	var notice error
	check := func(s *BindingSession) {
		if s.Pending != "" && !s.HoldReported {
			s.HoldReported, changed = true, true
			notice = errors.Join(notice, s.holdNotice())
		}
	}
	if r.Active != nil {
		check(r.Active)
	}
	for i := range r.Retiring {
		s := &r.Retiring[i]
		// a lost result save can leave the hold and the old login in the reservation
		if s.scrubHeldLogin() {
			changed = true
		}
		check(s)
	}
	return changed, notice
}

func (s *BindingSession) scrubHeldLogin() bool {
	if s.Pending == "" || (s.Login == (auth.Stored{}) && len(s.RejectedBearers) == 0) {
		return false
	}
	s.Login, s.RejectedBearers = auth.Stored{}, nil
	return true
}

func (s *BindingSession) holdNotice() error {
	return fmt.Errorf("revision %d: unconfirmed Discord %s, session requests for this connection are held and won't retry", s.Revision, s.Pending)
}

func (r *OwnerRecord) syncBinding(in ownerInputs, epoch string) (bool, error) {
	if !in.hasBinding && !in.absent {
		return false, nil
	}
	changed := false
	if in.absent && in.intentOK && (r.RemovedEpoch != epoch || r.RemovedSeq < in.intent.Seq) {
		// a remove/re-add in the same load still gives a report
		r.RemovedEpoch, r.RemovedSeq = epoch, in.intent.Seq
		changed = true
	}
	active := r.Active
	if active != nil && in.hasBinding && in.binding.Matches(active.Login) {
		return changed, nil
	}
	if active != nil {
		old := *active
		old.LastCard, old.RejectedCard = nil, nil
		if old.Handle != "" && old.Login.Dead && old.Pending == "" {
			old.Pending = remove
		}
		old.scrubHeldLogin()
		r.Retiring = append(r.Retiring, old)
		r.Active, changed = nil, true
		r.pruneRetiring()
	}
	if !in.hasBinding || r.bindingHeld(in.binding) {
		return changed, nil
	}
	if r.NextRevision == math.MaxUint64 {
		return false, errors.New("owner binding revisions exhausted")
	}
	r.NextRevision++
	b := in.binding
	r.Active = &BindingSession{
		Revision: r.NextRevision, Identity: identify(b.Seed, b.ClientID),
		Login: *auth.Reconcile(b.Seed, b.ClientID, nil),
	}
	r.CleanupTurn = false
	return true, nil
}

func (r *OwnerRecord) bindingHeld(b auth.Binding) bool {
	id := identify(b.Seed, b.ClientID)
	if slices.Contains(r.Spent, id) {
		return true
	}
	for _, s := range r.Retiring {
		if s.Identity == id || s.Identity == (bindingID{}) {
			return true
		}
	}
	return false
}

func (r *OwnerRecord) pruneRetiring() bool {
	n := len(r.Retiring)
	r.Retiring = slices.DeleteFunc(r.Retiring, func(s BindingSession) bool {
		if s.Handle != "" || s.Pending != "" {
			return false
		}
		if s.RenewalTried && s.Identity != (bindingID{}) && !slices.Contains(r.Spent, s.Identity) {
			r.Spent = append(r.Spent, s.Identity)
		}
		return true
	})
	return len(r.Retiring) != n
}

type revisionTokens struct {
	user    string
	rev     uint64
	store   OwnerStore
	record  *OwnerRecord
	saveErr error
}

func (v *revisionTokens) Load(user string) (auth.Stored, bool, error) {
	s, _ := v.record.session(v.rev)
	if user != v.user || s == nil || s.Login == (auth.Stored{}) {
		return auth.Stored{}, false, errors.New("credential revision missing")
	}
	return s.Login, true, nil
}

func (v *revisionTokens) Save(user string, next auth.Stored) error {
	s, _ := v.record.session(v.rev)
	if user != v.user || s == nil || s.Login.Seed != next.Seed || s.Login.ClientID != next.ClientID {
		v.saveErr = errors.New("credential revision changed")
		return v.saveErr
	}
	prev := s.Login
	s.Login = next
	if v.saveErr = v.store.SaveOwner(user, *v.record); v.saveErr != nil {
		s.Login = prev
	}
	return v.saveErr
}

func (o *Owner) run(user string, store OwnerStore, r *OwnerRecord, candidate mutation, otherAt int64) error {
	rev := candidate.rev
	work, notice := o.checkedWork(user, r, candidate)
	if !work.ready() {
		return errors.Join(notice, o.wakeAt(user, earlierDeadline(work.notBeforeMs, otherAt)))
	}
	s, active := r.session(rev)
	now := o.Now()
	firstRenewal := now.UnixMilli() >= s.RenewAfterMs && auth.NeedsRefresh(s.Login, now.Unix()) && !s.RenewalTried
	if firstRenewal {
		s.RenewalTried = true
		if err := store.SaveOwner(user, *r); err != nil {
			return errors.Join(notice, err)
		}
		var err error
		work, err = o.checkedWork(user, r, candidate)
		notice = errors.Join(notice, err)
		if !work.ready() {
			s.RenewalTried = false
			if err := store.SaveOwner(user, *r); err != nil {
				return errors.Join(notice, err)
			}
			return errors.Join(notice, o.wakeAt(user, earlierDeadline(work.notBeforeMs, otherAt)))
		}
	}
	prior := s.Login
	login := prior
	var renewErr error
	now = o.Now()
	waiting := now.UnixMilli() < s.RenewAfterMs
	if waiting {
		if firstRenewal {
			s.RenewalTried = false
			if err := store.SaveOwner(user, *r); err != nil {
				return errors.Join(notice, err)
			}
		}
	} else {
		tokens := &revisionTokens{user: user, rev: rev, store: store, record: r}
		login, renewErr = auth.EnsureFresh(user, tokens, o.Refresh, now.Unix())
		if tokens.saveErr != nil {
			return errors.Join(notice, fmt.Errorf("save credential result: %w", tokens.saveErr))
		}
		switch {
		case errors.Is(renewErr, auth.ErrRenewalRefused):
			refusedAt := o.Now().UnixMilli()
			s.RenewAfterMs = max(s.RenewAfterMs, addMs(refusedAt, renewalWait(renewErr)))
			if firstRenewal {
				s.RenewalTried = false
			}
			if s.renewalParked(work.op, refusedAt) {
				r.takeTurn(rev, active)
			}
			if err := store.SaveOwner(user, *r); err != nil {
				return errors.Join(notice, renewErr, fmt.Errorf("save token renewal wait: %w", err))
			}
		case renewErr == nil && s.RenewAfterMs != 0 && auth.NeedsRefresh(prior, now.Unix()):
			s.RenewAfterMs = 0
			if err := store.SaveOwner(user, *r); err != nil {
				return errors.Join(notice, fmt.Errorf("clear token renewal wait: %w", err))
			}
		}
	}
	work, inputErr := o.currentWork(user, r, rev)
	notice = errors.Join(notice, inputErr)
	if waiting && !work.ready() {
		return errors.Join(notice, o.wakeAgain(user))
	}
	if errors.Is(renewErr, auth.ErrRenewalRefused) {
		if (work.op != update && work.op != remove) || !s.canUse(prior, o.Now().Unix()) {
			return errors.Join(notice, renewErr, o.wakeAgain(user))
		}
		login, renewErr = prior, nil
	}
	if renewErr == nil && !s.canUse(login, o.Now().Unix()) {
		if waiting {
			return errors.Join(notice, o.wakeAgain(user))
		}
		if slices.Contains(s.RejectedBearers, identify(login.Access, "")) {
			s.Login.Access, s.Login.ExpiresAt = "", 0
		}
		renewErr = errors.New("no usable bearer after renewal")
	}
	if renewErr != nil {
		if !s.Login.Dead {
			s.backOff(o.Now().UnixMilli(), "")
		} else if errors.Is(renewErr, auth.ErrInvalidGrant) {
			renewErr = fmt.Errorf("reconnect required: %w", renewErr)
		}
		r.takeTurn(rev, active)
		if err := store.SaveOwner(user, *r); err != nil {
			return errors.Join(notice, renewErr, err)
		}
		return errors.Join(notice, renewErr, o.wakeAgain(user))
	}
	if !work.ready() {
		return errors.Join(notice, o.wakeAgain(user))
	}
	return errors.Join(notice, o.send(user, store, r, work, login, otherAt != 0 && o.armPublishWake != nil))
}

func renewalWait(err error) int64 {
	if refusal, ok := errors.AsType[*auth.RenewalRefusal](err); ok && refusal.WaitMs > 0 {
		return refusal.WaitMs
	}
	return 2_000
}

func (s *BindingSession) canUse(login auth.Stored, now int64) bool {
	return login == s.Login && auth.UsableBearer(login, now) &&
		!slices.Contains(s.RejectedBearers, identify(login.Access, ""))
}

func (o *Owner) currentWork(user string, r *OwnerRecord, rev uint64) (mutation, error) {
	if err := o.fence(); err != nil {
		return mutation{}, err
	}
	in := o.inputs(user)
	work, _, err := o.workFor(user, r, rev, in, o.Now().UnixMilli())
	return work, errors.Join(in.err, err)
}

func (o *Owner) checkedWork(user string, r *OwnerRecord, candidate mutation) (mutation, error) {
	// the reservation write can outlive a policy edit without either the track or login changing
	artOK := candidate.expiresMs == 0 || o.checkArt == nil || o.checkArt(candidate.art.guard)
	if err := o.fence(); err != nil {
		return mutation{}, err
	}
	in := o.inputs(user)
	now := o.Now().UnixMilli()
	next := r.action(candidate.rev, in, now)
	if next.expiresMs == 0 {
		return next, in.err
	}
	if !artOK || (candidate.art.untilMs != 0 && now >= candidate.art.untilMs) {
		return mutation{}, in.err
	}
	art := artSelection{}
	if next.epoch == candidate.epoch && next.seq == candidate.seq {
		art = candidate.art
	}
	return r.render(next, in, art, now), in.err
}

func (o *Owner) wakeAgain(user string) error {
	if o.Enqueue == nil {
		return nil
	}
	if err := o.fence(); err != nil {
		return err
	}
	return o.Enqueue(user)
}

func (o *Owner) wakeAt(user string, at int64) error {
	if at == 0 || o.armPublishWake == nil {
		return nil
	}
	if err := o.fence(); err != nil {
		return err
	}
	return o.armPublishWake(user, at)
}

func (o *Owner) send(user string, store OwnerStore, r *OwnerRecord, work mutation, login auth.Stored, reconsider bool) error {
	s, active := r.session(work.rev)
	prior := *s
	attempts, cleanupTurn, lastCleanup := r.AttemptMs, r.CleanupTurn, r.LastCleanup
	now := o.Now().UnixMilli()
	s.Pending, s.HoldReported = work.op, false
	r.AttemptMs = append(recentTimes(r.AttemptMs, now-rateWindowMs), now)
	r.takeTurn(work.rev, active)
	if err := store.SaveOwner(user, *r); err != nil {
		return err
	}

	// fence and the fresh intent need read after the KV write, that call can stall to
	guard := *r
	guard.AttemptMs = attempts
	if active {
		guard.Active = &prior
	} else {
		guard.Retiring = slices.Clone(r.Retiring)
		p, _ := guard.session(work.rev)
		*p = prior
	}
	final, inputErr := o.checkedWork(user, &guard, work)
	dispatchAt := o.Now()
	if !final.ready() || !work.same(final) || !s.canUse(login, dispatchAt.Unix()) ||
		(work.art.untilMs != 0 && dispatchAt.UnixMilli() >= work.art.untilMs) ||
		(work.expiresMs != 0 && dispatchAt.UnixMilli() >= work.expiresMs) {
		*s, r.AttemptMs = prior, attempts
		r.CleanupTurn, r.LastCleanup = cleanupTurn, lastCleanup
		if err := store.SaveOwner(user, *r); err != nil {
			return errors.Join(inputErr, err)
		}
		return errors.Join(inputErr, o.wakeAgain(user))
	}
	work = final

	creds := Creds{Access: login.Access, ClientID: login.ClientID}
	var handle string
	var wireErr error
	if work.op == remove {
		wireErr = o.Publisher.Clear(user, s.Handle, creds)
	} else {
		handle, wireErr = o.Publisher.Publish(user, work.desired, s.Handle, creds)
		if wireErr == nil && strings.TrimSpace(handle) == "" {
			wireErr = &SessionError{Op: work.op, Kind: Uncertain}
		}
	}
	finishedAt := o.Now().UnixMilli()
	r.AttemptMs[len(r.AttemptMs)-1] = max(now, finishedAt)
	recoverNow := r.finish(s, work, handle, wireErr, finishedAt)
	parkedRetirement := !active && (s.Pending != "" || s.WaitUntilMs > finishedAt)
	if s.Pending != "" {
		wireErr = errors.Join(wireErr, s.holdNotice())
		if !active {
			s.scrubHeldLogin()
		}
	}
	r.pruneRetiring()
	saveErr := store.SaveOwner(user, *r)
	if saveErr != nil {
		return errors.Join(inputErr, wireErr, saveErr)
	}
	readyRetirement, laterRetirement := r.retirementWork(o.Now().UnixMilli(), 0)
	throttled, ok := errors.AsType[*SessionError](wireErr)
	if reconsider || recoverNow || (o.armPublishWake != nil && ok && throttled.Kind == Throttled) ||
		(parkedRetirement && o.armPublishWake != nil) ||
		(active && (readyRetirement != 0 || laterRetirement != 0 && o.armPublishWake != nil)) || (work.op == remove && wireErr == nil) {
		return errors.Join(inputErr, wireErr, o.wakeAgain(user))
	}
	return errors.Join(inputErr, wireErr)
}

func (r *OwnerRecord) takeTurn(rev uint64, active bool) {
	r.CleanupTurn = active
	if !active {
		r.LastCleanup = rev
	}
}
