package presence

import (
	"encoding/json"
	"errors"
	"fmt"

	"atrophy/navirpc/internal/art"
)

type KV interface {
	Get(key string) ([]byte, bool, error)
	Set(key string, value []byte) error
	SetWithTTL(key string, value []byte, seconds int64) error
	Delete(key string) error
	List(prefix string) ([]string, error)
}

type runtimeStore struct{ KV }

func (s runtimeStore) LoadOwner(user string) (OwnerRecord, bool, error) {
	key, err := ListenerKey(OwnerPrefix, user)
	if err != nil {
		return OwnerRecord{}, false, err
	}
	b, found, err := s.Get(key)
	if err != nil || !found {
		return OwnerRecord{}, false, err
	}
	r, err := DecodeOwner(b)
	return r, err == nil, err
}

func (s runtimeStore) SaveOwner(user string, r OwnerRecord) error {
	key, err := ListenerKey(OwnerPrefix, user)
	if err != nil {
		return err
	}
	b, err := EncodeOwner(r)
	if err != nil {
		return err
	}
	if err := s.Set(key, b); err != nil {
		return fmt.Errorf("save owner: %w", err)
	}
	return nil
}

func (s runtimeStore) ReadLegacy(key string) ([]byte, bool, error) { return s.Get(key) }
func (s runtimeStore) RemoveLegacy(key string) error               { return s.Delete(key) }

func (s runtimeStore) load() (LoadState, bool, error) {
	var l LoadState
	found, err := s.read(LoadKey, &l, "Version", "Epoch", "StartedMs", "Ready")
	if found && !l.valid() {
		return LoadState{}, false, errors.New("invalid publisher load")
	}
	return l, found, err
}

func (l LoadState) valid() bool {
	return l.Version == OwnerVersion && l.Epoch != "" && l.StartedMs > 0
}

func (s runtimeStore) intent(user string) (Intent, bool, error) {
	key, err := ListenerKey(IntentPrefix, user)
	if err != nil {
		return Intent{}, false, err
	}
	b, found, err := s.Get(key)
	if err != nil || !found {
		return Intent{}, false, err
	}
	var i Intent
	raw := struct {
		*Intent
		Report json.RawMessage
	}{Intent: &i}
	if err := decodeRecordWithMap(b, &raw, "Displaced", "Epoch", "Seq", "Playing", "Report", "?Displaced"); err != nil {
		return Intent{}, false, err
	}
	report := struct {
		*Report
		Track json.RawMessage
	}{Report: &i.Report}
	if err := decodeRecord(raw.Report, &report, "Player", "TrackID", "State", "Track", "AtMs", "PositionMs", "Rate"); err != nil {
		return Intent{}, false, err
	}
	if err := decodeRecord(report.Track, &i.Report.Track, "Title", "Artist", "AlbumArtist", "Album", "RGID", "AlbumID", "DurationMs"); err != nil {
		return Intent{}, false, err
	}
	if !validIntent(i) {
		return Intent{}, false, errors.New("invalid playback intent")
	}
	return i, true, nil
}

func (s runtimeStore) catalog() (art.CatalogCache, error) {
	b, found, err := s.Get(catalogKey)
	if err != nil {
		return art.CatalogCache{}, fmt.Errorf("read artwork catalog: %w", err)
	}
	if !found {
		return art.CatalogCache{}, nil
	}
	return art.DecodeCatalogCache(b)
}

func (s runtimeStore) art(user string) (artMemo, error) {
	key, err := ListenerKey(artPrefix, user)
	if err != nil {
		return artMemo{}, err
	}
	var m artMemo
	found, err := s.read(key, &m, "For", "UntilMs", "Evidence")
	if err != nil {
		return artMemo{}, fmt.Errorf("read listener artwork: %w", err)
	}
	if found && (m.For.Epoch == "" || m.For.Player == "" || m.For.TrackID == "" ||
		m.For.Policy == "" || m.For.Revision == 0 || m.UntilMs <= 0) {
		return artMemo{}, errors.New("invalid art memo")
	}
	return m, nil
}

func (s runtimeStore) saveArt(user string, m artMemo, seconds int64) error {
	key, err := ListenerKey(artPrefix, user)
	if err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.SetWithTTL(key, b, seconds)
}

func (s runtimeStore) read(key string, dst any, required ...string) (bool, error) {
	b, found, err := s.Get(key)
	if err != nil || !found {
		return false, err
	}
	err = decodeRecord(b, dst, required...)
	return err == nil, err
}

func (s runtimeStore) save(key string, record any) error {
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.Set(key, b)
}
