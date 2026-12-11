package auth

import (
	"errors"
	"math"
	"testing"
)

type fakeStore struct {
	s       Stored
	ok      bool
	saved   *Stored
	loadErr error
	saveErr error
}

func (f *fakeStore) Load(string) (Stored, bool, error) { return f.s, f.ok, f.loadErr }
func (f *fakeStore) Save(_ string, s Stored) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	cp := s
	f.saved = &cp
	f.s = s
	return nil
}

type fakeRefresher struct {
	access, refresh string
	expiresIn       int64
	err             error
	calls           int
}

func (f *fakeRefresher) Refresh(string, string) (string, string, int64, error) {
	f.calls++
	return f.access, f.refresh, f.expiresIn, f.err
}

func TestEnsureFresh_ReadFailureDoesNotRefresh(t *testing.T) {
	readErr := errors.New("read failed")
	store := &fakeStore{s: Stored{Refresh: "r"}, ok: true, loadErr: readErr}
	rf := &fakeRefresher{}
	got, err := EnsureFresh("u", store, rf, 100)
	if !errors.Is(err, readErr) || got != (Stored{}) || rf.calls != 0 {
		t.Fatalf("refresh after failed read: err=%v calls=%d", err, rf.calls)
	}
}

func TestEnsureFresh_ValidTokenNoRefresh(t *testing.T) {
	store := &fakeStore{s: Stored{Refresh: "r", Access: "saved", ExpiresAt: 1_000_000}, ok: true}
	rf := &fakeRefresher{}
	got, err := EnsureFresh("u", store, rf, 100)
	if err != nil || rf.calls != 0 || got.Access != "saved" {
		t.Fatalf("valid token should not refresh: err=%v calls=%d", err, rf.calls)
	}
}

func TestEnsureFresh_PersistsRotatedTokenBeforeReturn(t *testing.T) {
	store := &fakeStore{s: Stored{Refresh: "old", ExpiresAt: 0}, ok: true}
	rf := &fakeRefresher{access: "new-at", refresh: "new-rt", expiresIn: 604800}
	got, err := EnsureFresh("u", store, rf, 1000)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if store.saved == nil || store.saved.Refresh != "new-rt" {
		t.Fatal("rotated refresh token must be persisted (write-before-use)")
	}
	if got.Access != "new-at" || got.ExpiresAt != 1000+604800 {
		t.Fatalf("returned token wrong: %+v", got)
	}
}

func TestEnsureFresh_KeepsRefreshWithoutReplacement(t *testing.T) {
	store := &fakeStore{s: Stored{Refresh: "old"}, ok: true}
	rf := &fakeRefresher{access: "new", expiresIn: 60}
	got, err := EnsureFresh("u", store, rf, 100)
	want := Stored{Refresh: "old", Access: "new", ExpiresAt: 160}
	if err != nil || got != want || store.saved == nil || *store.saved != want {
		t.Fatalf("grant without rotation: err=%v saved=%t", err, store.saved != nil)
	}
}

func TestEnsureFresh_SaveFailureReturnsError(t *testing.T) {
	saved := Stored{Refresh: "r1", Access: "old", ExpiresAt: 110}
	diskErr := errors.New("kv down")
	store := &fakeStore{s: saved, ok: true, saveErr: diskErr}
	rf := &fakeRefresher{access: "at", refresh: "rt", expiresIn: 100}
	got, err := EnsureFresh("u", store, rf, 100)
	if !errors.Is(err, diskErr) || errors.Is(err, ErrRenewalRefused) || got != (Stored{}) || store.s != saved {
		t.Fatalf("failed rotation write: err=%v", err)
	}
}

func TestEnsureFresh_RenewalRefused(t *testing.T) {
	saved := Stored{Refresh: "r1", Access: "old", ExpiresAt: 110}
	store := &fakeStore{s: saved, ok: true}
	rf := &fakeRefresher{err: ErrRenewalRefused}
	got, err := EnsureFresh("u", store, rf, 100)
	if !errors.Is(err, ErrRenewalRefused) || got != (Stored{}) || store.saved != nil {
		t.Fatalf("refused renewal: err=%v", err)
	}
}

func TestEnsureFresh_PartialRotation(t *testing.T) {
	store := &fakeStore{ok: true, s: Stored{Refresh: "r1", Access: "old", ExpiresAt: 110}}
	rf := &fakeRefresher{refresh: "r2", err: errors.New("invalid lifetime")}
	got, err := EnsureFresh("u", store, rf, 100)
	want := Stored{Refresh: "r2", Access: "old", ExpiresAt: 110}
	if err == nil || errors.Is(err, ErrRenewalRefused) || got != (Stored{}) || store.s != want {
		t.Fatalf("bad bearer lost the rotation or authorized publication: err=%v", err)
	}
}

func TestEnsureFresh_BlankBearerKeepsRotation(t *testing.T) {
	store := &fakeStore{ok: true, s: Stored{Refresh: "r1", Access: "old", ExpiresAt: 110}}
	rf := &fakeRefresher{access: " \t", refresh: "r2", expiresIn: 7200}
	got, err := EnsureFresh("u", store, rf, 100)
	if err == nil || got != (Stored{}) || store.s != (Stored{Refresh: "r2", Access: "old", ExpiresAt: 110}) {
		t.Fatalf("blank bearer lost a rotation or escaped refresh: %v", err)
	}
}

func TestEnsureFresh_OverflowingLifetime(t *testing.T) {
	store := &fakeStore{ok: true, s: Stored{Refresh: "r1"}}
	rf := &fakeRefresher{access: "at", refresh: "r2", expiresIn: 100}
	got, err := EnsureFresh("u", store, rf, math.MaxInt64-50)
	if err == nil || got != (Stored{}) || store.s != (Stored{Refresh: "r2"}) {
		t.Fatalf("accepted overflowing bearer or lost its rotation: err=%v", err)
	}
}

func TestEnsureFresh_InvalidGrantMarksDead(t *testing.T) {
	store := &fakeStore{s: Stored{Refresh: "old", Access: "old-access", ExpiresAt: 1100}, ok: true}
	rf := &fakeRefresher{err: ErrInvalidGrant}
	got, err := EnsureFresh("u", store, rf, 1000)
	if !errors.Is(err, ErrInvalidGrant) || !got.Dead || got.Access != "" {
		t.Fatalf("invalid_grant did not block the bearer: err=%v", err)
	}
	if store.saved == nil || !store.saved.Dead {
		t.Fatal("dead flag must be persisted")
	}
}

func TestEnsureFresh_DeadMarkSaveFailureSurfaces(t *testing.T) {
	diskErr := errors.New("disk full")
	store := &fakeStore{s: Stored{Refresh: "rt", ExpiresAt: 0}, ok: true, saveErr: diskErr}
	rf := &fakeRefresher{err: ErrInvalidGrant}
	got, err := EnsureFresh("u", store, rf, 1000)
	if !errors.Is(err, ErrInvalidGrant) || !errors.Is(err, diskErr) || got != (Stored{}) {
		t.Fatalf("dead-mark save failure rides with the sentinel: %v", err)
	}
}
