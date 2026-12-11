//go:build wasip1

package main

import (
	"bytes"
	"encoding/json"
	"errors"

	"atrophy/navirpc/internal/auth"
	"atrophy/navirpc/internal/presence"
	"github.com/navidrome/navidrome/plugins/pdk/go/host"
)

// kvStore adapts navidrome's kv-store to auth.TokenStore, keyed per navidrome user.
type kvStore struct{}

func (kvStore) Load(username string) (auth.Stored, bool, error) {
	var s auth.Stored
	ok, err := loadRecord("token:"+username, &s, "Seed", "Refresh", "ClientID", "Access", "ExpiresAt", "Dead")
	if err != nil || !ok {
		return auth.Stored{}, false, err
	}
	// old init wrote this for blank config, there's no rotation here to lose
	if s == (auth.Stored{ClientID: centralClientID}) {
		return s, true, nil
	}
	if s.Seed == "" || s.Refresh == "" || s.ClientID == "" {
		return auth.Stored{}, false, errors.New("incomplete token record")
	}
	return s, true, nil
}

func (kvStore) Save(username string, s auth.Stored) error {
	return saveRecord("token:"+username, s)
}

type boundTokenStore struct {
	kvStore
	binding auth.Binding
}

func (s boundTokenStore) Load(username string) (auth.Stored, bool, error) {
	cur, ok, err := s.kvStore.Load(username)
	if err != nil || !ok {
		return cur, ok, err
	}
	if !s.binding.Matches(cur) {
		return auth.Stored{}, false, errors.New("stored token belongs to a different binding")
	}
	return cur, true, nil
}

// the report path's state, the presence snapshot plus the art memo for the current
// album. the memo keeps misses too, the cover isnt going to appear on the fifth ask
type playbackState struct {
	presence.Snapshot
	ArtKey string
	ArtURL string
}

func loadSnapshot(username string) (playbackState, bool, error) {
	var st playbackState
	ok, err := loadRecord("playback:"+username, &st, "Seq", "PendingClearAt", "LastKind", "LastAct", "ArtKey", "ArtURL")
	if err != nil || !ok {
		return playbackState{}, false, err
	}
	return st, true, nil
}

func saveSnapshot(username string, st playbackState) error {
	return saveRecord("playback:"+username, st)
}

func loadPresence(username string) (presence.PubState, bool, error) {
	var ps presence.PubState
	ok, err := loadRecord("presence:"+username, &ps, "SessionToken")
	if err != nil || !ok {
		return presence.PubState{}, false, err
	}
	return ps, true, nil
}

func savePresence(username string, ps presence.PubState) error {
	return saveRecord("presence:"+username, ps)
}

func loadRecord(key string, dst any, required ...string) (bool, error) {
	b, ok, err := host.KVStoreGet(key)
	if err != nil || !ok {
		return false, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil || fields == nil {
		return false, errors.New("invalid kv record")
	}
	for _, name := range required {
		raw := fields[name]
		if raw == nil || bytes.Equal(raw, []byte("null")) {
			return false, errors.New("incomplete kv record")
		}
	}
	if json.Unmarshal(b, dst) != nil {
		return false, errors.New("invalid kv record")
	}
	return true, nil
}

func saveRecord(key string, record any) error {
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return host.KVStoreSet(key, b)
}
