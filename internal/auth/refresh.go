package auth

import (
	"errors"
	"math"
)

var (
	ErrInvalidGrant   = errors.New("invalid_grant")
	ErrRenewalRefused = errors.New("token renewal refused")
)

type RenewalRefusal struct{ WaitMs int64 }

func (*RenewalRefusal) Error() string { return ErrRenewalRefused.Error() }
func (*RenewalRefusal) Unwrap() error { return ErrRenewalRefused }

type TokenStore interface {
	Load(userID string) (Stored, bool, error)
	Save(userID string, s Stored) error
}

type Refresher interface {
	// discord can rotate the refresh token and still botch the bearer, save a returned replacement even on error
	Refresh(clientID, refreshToken string) (access, newRefresh string, expiresIn int64, err error)
}

func EnsureFresh(userID string, store TokenStore, rf Refresher, now int64) (Stored, error) {
	cur, ok, err := store.Load(userID)
	if err != nil {
		return Stored{}, renewalStoreError(err)
	}
	if !ok {
		return Stored{}, errors.New("no token for user")
	}
	if cur.Dead {
		return Stored{Dead: true}, ErrInvalidGrant
	}
	if cur.Refresh == "" {
		return Stored{}, errors.New("no refresh token for user")
	}
	if !NeedsRefresh(cur, now) {
		return cur, nil
	}

	access, newRefresh, expiresIn, err := rf.Refresh(cur.ClientID, cur.Refresh)
	if errors.Is(err, ErrInvalidGrant) {
		cur.Dead = true
		// a lost dead flag means every report retries the refresh forever,
		// so a failed save rides out with the sentinel
		if saveErr := store.Save(userID, cur); saveErr != nil {
			return Stored{}, errors.Join(ErrInvalidGrant, renewalStoreError(saveErr))
		}
		return Stored{Dead: true}, ErrInvalidGrant
	}

	next := cur
	if newRefresh != "" {
		next.Refresh = newRefresh
	}
	if err == nil && (!HasBearer(access) || expiresIn <= 0 || now > math.MaxInt64-expiresIn) {
		err = errors.New("invalid bearer in refresh reply")
	}
	if err != nil {
		if next.Refresh != cur.Refresh {
			if saveErr := store.Save(userID, next); saveErr != nil {
				return Stored{}, renewalStoreError(saveErr)
			}
		}
		if errors.Is(err, ErrRenewalRefused) && (access != "" || newRefresh != "" || expiresIn != 0) {
			err = errors.New("unexpected grant on refused renewal")
		}
		return Stored{}, err
	}
	next.Access, next.ExpiresAt = access, now+expiresIn
	if err := store.Save(userID, next); err != nil {
		return Stored{}, renewalStoreError(err)
	}
	return next, nil
}

func renewalStoreError(err error) error {
	if errors.Is(err, ErrRenewalRefused) {
		return errors.New("token store operation failed")
	}
	return err
}
