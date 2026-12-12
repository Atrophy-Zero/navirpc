//go:build wasip1

package main

import (
	"errors"
	"strings"

	"github.com/navidrome/navidrome/plugins/pdk/go/host"
)

type kvStore struct{}

func (kvStore) Get(key string) ([]byte, bool, error) {
	b, ok, err := host.KVStoreGet(key)
	if err != nil {
		return nil, false, errors.New("host KV read failed")
	}
	return b, ok, nil
}

func (kvStore) Set(key string, b []byte) error {
	return kvWriteError(host.KVStoreSet(key, b), "host KV write failed")
}

func (kvStore) SetWithTTL(key string, b []byte, seconds int64) error {
	return kvWriteError(host.KVStoreSetWithTTL(key, b, seconds), "host art write failed")
}

func kvWriteError(err error, fallback string) error {
	if err == nil {
		return nil
	}
	// the pdk only hands us text here, dont pass through whatever sqlite put in it
	if strings.HasPrefix(err.Error(), "storage limit exceeded: would use ") {
		return errors.New("host KV storage limit exceeded")
	}
	return errors.New(fallback)
}

func (kvStore) List(prefix string) ([]string, error) {
	keys, err := host.KVStoreList(prefix)
	if err != nil {
		return nil, errors.New("host KV list failed")
	}
	return keys, nil
}

func (kvStore) Delete(key string) error {
	if err := host.KVStoreDelete(key); err != nil {
		return errors.New("host KV delete failed")
	}
	return nil
}
