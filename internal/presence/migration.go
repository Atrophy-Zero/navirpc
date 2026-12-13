package presence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"atrophy/navirpc/internal/auth"
)

const (
	OwnerVersion = 2
	OwnerPrefix  = "v2:owner:"
	IntentPrefix = "v2:intent:"
	LoadKey      = "v2:load"
	ScanKey      = "v2:scan"
)

const (
	create = "create"
	update = "update"
	remove = "delete"
)

type OwnerRecord struct {
	Version      int
	Imported     bool
	LegacyClean  bool
	NextRevision uint64
	Active       *BindingSession `json:",omitzero"`
	Retiring     []BindingSession
	Spent        []bindingID
	LastGoodLook *Look `json:",omitzero"`
	AttemptMs    []int64
	RateUntilMs  int64
	CleanupTurn  bool
	LastCleanup  uint64
	RemovedEpoch string
	RemovedSeq   uint64
}

type bindingID [sha256.Size]byte

func (id bindingID) MarshalText() ([]byte, error) {
	return hex.AppendEncode(nil, id[:]), nil
}

func (id *bindingID) UnmarshalText(b []byte) error {
	if len(b) != hex.EncodedLen(len(id)) {
		return errors.New("invalid binding fingerprint")
	}
	_, err := hex.Decode(id[:], b)
	return err
}

func identify(seed, app string) bindingID {
	return sha256.Sum256([]byte(strconv.Itoa(len(app)) + ":" + app + seed))
}

type BindingSession struct {
	Revision        uint64
	Identity        bindingID   `json:",omitzero"`
	Login           auth.Stored `json:",omitzero"`
	Handle          string
	Pending         string
	WaitUntilMs     int64
	WaitOp          string
	RenewAfterMs    int64 `json:",omitzero"`
	LastSuccessMs   int64
	Failures        int
	NeedsClear      bool
	RenewalTried    bool
	TriedRecovery   bool
	RejectedBearers []bindingID
	HoldReported    bool
	LastCard        *Activity `json:",omitzero"`
	RejectedCard    *Activity `json:",omitzero"`
}

type OwnerStore interface {
	LoadOwner(user string) (OwnerRecord, bool, error)
	// save the whole record before returning, keep an alias and the next edit can rewrite saved state for free
	SaveOwner(user string, record OwnerRecord) error
	ReadLegacy(key string) ([]byte, bool, error)
	RemoveLegacy(key string) error
}

func ListenerKey(prefix, user string) (string, error) {
	switch prefix {
	case OwnerPrefix, IntentPrefix, artPrefix, publishHintPrefix:
	default:
		return "", errors.New("invalid listener key prefix")
	}
	if strings.TrimSpace(user) == "" || !utf8.ValidString(user) || len(prefix)+len(user) > 256 {
		return "", errors.New("invalid listener key")
	}
	return prefix + user, nil
}

func EncodeOwner(rec OwnerRecord) ([]byte, error) {
	if err := rec.validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, errors.New("invalid owner record")
	}
	return b, nil
}

func DecodeOwner(b []byte) (OwnerRecord, error) {
	var rec OwnerRecord
	if err := decodeRecord(b, &rec, "Version", "Imported", "LegacyClean", "NextRevision", "?Retiring", "?Spent", "?AttemptMs",
		"RateUntilMs", "CleanupTurn", "LastCleanup", "RemovedEpoch", "RemovedSeq"); err != nil {
		return OwnerRecord{}, fmt.Errorf("read owner: %w", err)
	}
	if err := rec.validate(); err != nil {
		return OwnerRecord{}, err
	}
	return rec, nil
}

func (s *BindingSession) UnmarshalJSON(b []byte) error {
	type session BindingSession
	var login struct{ Login json.RawMessage }
	if json.Unmarshal(b, &login) != nil {
		return errors.New("invalid revision record")
	}
	if login.Login != nil {
		var stored auth.Stored
		if err := decodeRecord(login.Login, &stored, "Seed", "Refresh", "ClientID", "Access", "ExpiresAt", "Dead"); err != nil {
			return err
		}
	}
	return decodeRecord(b, (*session)(s), "Revision", "Handle", "Pending", "?RejectedBearers",
		"WaitUntilMs", "WaitOp", "LastSuccessMs", "Failures", "NeedsClear", "RenewalTried", "TriedRecovery", "HoldReported")
}

func (r OwnerRecord) validate() error {
	if r.Version != OwnerVersion || !r.Imported {
		return errors.New("unsupported or incomplete owner record")
	}
	if r.RateUntilMs < 0 || r.LastCleanup > r.NextRevision || (r.RemovedEpoch == "" && r.RemovedSeq != 0) {
		return errors.New("invalid owner record")
	}
	for _, at := range r.AttemptMs {
		if at <= 0 {
			return errors.New("invalid owner attempt time")
		}
	}
	if slices.Contains(r.Spent, (bindingID{})) {
		return errors.New("missing spent binding fingerprint")
	}
	seen := make(map[uint64]bool)
	check := func(s BindingSession, active bool) error {
		if s.Revision == 0 || s.Revision > r.NextRevision || seen[s.Revision] ||
			s.WaitUntilMs < 0 || s.RenewAfterMs < 0 || s.LastSuccessMs < 0 || s.Failures < 0 {
			return errors.New("invalid owner revision")
		}
		seen[s.Revision] = true
		if s.Login != (auth.Stored{}) {
			if !validLogin(s.Login) || s.Identity != identify(s.Login.Seed, s.Login.ClientID) {
				return errors.New("invalid owner credential")
			}
		} else if active || s.Pending == "" {
			return errors.New("missing owner credential")
		}
		if slices.Contains(s.RejectedBearers, (bindingID{})) {
			return errors.New("missing rejected bearer fingerprint")
		}
		if s.Handle != "" && strings.TrimSpace(s.Handle) == "" {
			return errors.New("invalid owner handle")
		}
		switch s.Pending {
		case "":
		case create:
			if s.Handle != "" {
				return errors.New("invalid create reservation")
			}
		case update, remove:
			if s.Handle == "" {
				return errors.New("reservation missing handle")
			}
		default:
			return errors.New("unknown session reservation")
		}
		if (s.LastCard != nil || s.NeedsClear) && s.Handle == "" {
			return errors.New("missing owner handle")
		}
		if s.WaitOp != "" && s.WaitOp != create && s.WaitOp != update && s.WaitOp != remove {
			return errors.New("unknown session wait")
		}
		return nil
	}
	if r.Active != nil {
		if err := check(*r.Active, true); err != nil {
			return err
		}
	}
	for _, s := range r.Retiring {
		if err := check(s, false); err != nil {
			return err
		}
	}
	return nil
}

func validLogin(s auth.Stored) bool {
	return strings.TrimSpace(s.Seed) != "" && strings.TrimSpace(s.ClientID) != "" &&
		strings.TrimSpace(s.Refresh) != "" && s.ExpiresAt >= 0 &&
		(s.Access == "" || (auth.HasBearer(s.Access) && s.ExpiresAt > 0))
}

type legacyPlayback struct {
	Seq            int64
	PendingClearAt int64
	LastKind       string
	LastAct        Activity
	ArtKey, ArtURL string
}

type legacyPublication struct {
	PublishedSeq     int64
	SessionToken     string
	LastPublishMs    int64
	PublishTimes     []int64
	BackoffUntil     int64
	RateLimitedUntil int64
	Fails            int
}

type legacyRecords struct {
	play        legacyPlayback
	pub         legacyPublication
	login       auth.Stored
	used        bool
	hasPlayback bool
	seenKeys    []string
}

func decodeRecord(b []byte, dst any, required ...string) error {
	return decodeRecordWithMap(b, dst, "", required...)
}

func decodeRecordWithMap(b []byte, dst any, mapField string, required ...string) error {
	var fields map[string]json.RawMessage
	if !utf8.Valid(b) || json.Unmarshal(b, &fields) != nil || fields == nil {
		return errors.New("invalid kv record")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if !uniqueJSON(d, mapField, false) {
		return errors.New("invalid kv record")
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil {
		return errors.New("invalid kv record")
	}
	for _, name := range required {
		key, nullable := strings.CutPrefix(name, "?")
		if raw := fields[key]; raw == nil || (!nullable && bytes.Equal(raw, []byte("null"))) {
			return errors.New("incomplete kv record")
		}
	}
	return nil
}

func uniqueJSON(d *json.Decoder, mapField string, exactKeys bool) bool {
	token, err := d.Token()
	if err != nil {
		return false
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return false
			}
			mapValue := mapField != "" && name == mapField
			if !exactKeys {
				// struct keys get folded by go JSON decoder
				name = strings.ToUpper(strings.ToLower(name))
			}
			if seen[name] || !uniqueJSON(d, "", mapValue) {
				return false
			}
			seen[name] = true
		}
	case json.Delim('['):
		for d.More() {
			if !uniqueJSON(d, "", false) {
				return false
			}
		}
	default:
		return true
	}
	_, err = d.Token()
	return err == nil
}

func readLegacy(user string, store OwnerStore) (legacyRecords, error) {
	var old legacyRecords
	entries := []struct {
		prefix   string
		dst      any
		required []string
	}{
		{"playback:", &old.play, []string{"Seq", "PendingClearAt", "LastKind", "LastAct", "ArtKey", "ArtURL"}},
		{"presence:", &old.pub, []string{"SessionToken"}},
		{"token:", &old.login, []string{"Seed", "Refresh", "ClientID", "Access", "ExpiresAt", "Dead"}},
	}
	raw := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		key := entry.prefix + user
		b, found, err := store.ReadLegacy(key)
		if err != nil {
			return legacyRecords{}, fmt.Errorf("read legacy %s %w", entry.prefix, err)
		}
		if found {
			raw[entry.prefix] = b
			old.seenKeys = append(old.seenKeys, key)
		}
	}
	for _, entry := range entries {
		if b, found := raw[entry.prefix]; found {
			if err := decodeRecord(b, entry.dst, entry.required...); err != nil {
				return legacyRecords{}, fmt.Errorf("read legacy %s %w", entry.prefix, err)
			}
		}
	}
	if old.play.Seq < 0 || old.play.PendingClearAt < 0 ||
		(old.play.LastKind != "" && old.play.LastKind != "play" && old.play.LastKind != "clear") ||
		(old.play.LastKind == "play" && (old.play.Seq == 0 || old.play.LastAct.Platform == "")) ||
		old.pub.PublishedSeq < 0 || old.pub.LastPublishMs < 0 || old.pub.BackoffUntil < 0 ||
		old.pub.RateLimitedUntil < 0 || old.pub.Fails < 0 ||
		(old.pub.SessionToken != "" && strings.TrimSpace(old.pub.SessionToken) == "") {
		return legacyRecords{}, errors.New("invalid legacy playback or publication state")
	}
	for _, at := range old.pub.PublishTimes {
		if at <= 0 {
			return legacyRecords{}, errors.New("invalid legacy attempt time")
		}
	}
	if _, found := raw["token:"]; found {
		s := &old.login
		// a issued but blank bearer means a renewal still took place
		used := s.Refresh != s.Seed || s.Access != "" || s.Dead || s.ExpiresAt != 0
		if !auth.HasBearer(s.Access) {
			s.Access = ""
		}
		if validLogin(*s) {
			old.used = used
		} else {
			// the old blank row has an app ID and nothing a refresh could use
			if strings.TrimSpace(s.ClientID) == "" || *s != (auth.Stored{ClientID: s.ClientID}) {
				return legacyRecords{}, errors.New("invalid legacy credential")
			}
			*s = auth.Stored{}
		}
	}
	_, old.hasPlayback = raw["playback:"]
	return old, nil
}

func (old legacyRecords) owner() (OwnerRecord, error) {
	r := OwnerRecord{
		Version: OwnerVersion, Imported: true, LegacyClean: len(old.seenKeys) == 0,
		AttemptMs: old.pub.PublishTimes, RateUntilMs: old.pub.RateLimitedUntil,
	}
	hasLogin := old.login != (auth.Stored{})
	hasHandle := old.pub.SessionToken != ""
	hasHistory := old.play.LastKind == "play" || old.play.Seq > 1 ||
		old.pub.LastPublishMs != 0 || len(old.pub.PublishTimes) != 0 ||
		old.pub.Fails != 0 || old.pub.BackoffUntil != 0 || old.pub.RateLimitedUntil != 0
	if !hasLogin && !hasHandle && !hasHistory {
		return r, nil
	}
	r.NextRevision = 1
	s := BindingSession{
		Revision: 1, Login: old.login, Handle: old.pub.SessionToken, NeedsClear: hasHandle,
		LastSuccessMs: old.pub.LastPublishMs, WaitUntilMs: old.pub.BackoffUntil, Failures: old.pub.Fails,
		RenewalTried: old.used || hasHistory,
	}
	if s.WaitUntilMs != 0 {
		s.WaitOp = update
	}
	if hasLogin {
		s.Identity = identify(s.Login.Seed, s.Login.ClientID)
	}
	var notice error
	switch {
	case !old.used && (hasHandle || hasHistory):
		// init could have just swapped in a different account's seed, who knows whose card this is
		hold := BindingSession{Revision: 1, Handle: s.Handle, NeedsClear: hasHandle, Pending: create, HoldReported: true}
		notice = errors.New("legacy session requests held: no safe Discord account match for prior playback")
		if hasHandle {
			hold.Pending = remove
			notice = errors.New("legacy cleanup held: no safe Discord account match for saved handle")
		}
		r.Retiring = append(r.Retiring, hold)
		if hasLogin {
			r.NextRevision++
			r.Active = &BindingSession{Revision: r.NextRevision, Identity: s.Identity, Login: s.Login}
		}
	case !hasHandle && (hasHistory || (old.used && !old.hasPlayback)):
		s.Pending, s.HoldReported = create, true
		r.Active = &s
		notice = errors.New("legacy create may have succeeded, session requests for this connection are held and won't retry")
	default:
		r.Active = &s
	}
	return r, notice
}

func ImportLegacy(user string, store OwnerStore) error {
	_, err := importLegacy(user, store)
	return err
}

func importLegacy(user string, store OwnerStore) (OwnerRecord, error) {
	if _, err := ListenerKey(OwnerPrefix, user); err != nil {
		return OwnerRecord{}, err
	}
	r, found, err := store.LoadOwner(user)
	if err != nil {
		return OwnerRecord{}, err
	}
	var keys []string
	var notice error
	if found {
		if err := r.validate(); err != nil {
			return OwnerRecord{}, err
		}
		if r.LegacyClean {
			return r, nil
		}
		for _, prefix := range []string{"playback:", "presence:", "token:"} {
			key := prefix + user
			if _, found, err := store.ReadLegacy(key); err != nil {
				return OwnerRecord{}, fmt.Errorf("check legacy %s %w", prefix, err)
			} else if found {
				keys = append(keys, key)
			}
		}
	} else {
		old, err := readLegacy(user, store)
		if err != nil {
			return OwnerRecord{}, err
		}
		r, notice = old.owner()
		keys = old.seenKeys
		// save the owner first
		if err := store.SaveOwner(user, r); err != nil {
			return OwnerRecord{}, fmt.Errorf("save legacy import: %w", err)
		}
	}
	for _, key := range keys {
		if err := store.RemoveLegacy(key); err != nil {
			return OwnerRecord{}, errors.Join(notice, fmt.Errorf("remove legacy record: %w", err))
		}
	}
	if !r.LegacyClean {
		r.LegacyClean = true
		if err := store.SaveOwner(user, r); err != nil {
			return OwnerRecord{}, errors.Join(notice, fmt.Errorf("save legacy cleanup: %w", err))
		}
	}
	return r, notice
}
