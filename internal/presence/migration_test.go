package presence

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

var errStore = errors.New("store failed")

type memoryOwnerStore struct {
	rows     map[string]json.RawMessage
	writes   int
	failSave int
	failRead string
	failDrop string
}

func (s *memoryOwnerStore) LoadOwner(user string) (OwnerRecord, bool, error) {
	key := OwnerPrefix + user
	if key == s.failRead {
		return OwnerRecord{}, false, errStore
	}
	raw, found := s.rows[key]
	if !found {
		return OwnerRecord{}, false, nil
	}
	r, err := DecodeOwner(raw)
	return r, err == nil, err
}

func (s *memoryOwnerStore) SaveOwner(user string, r OwnerRecord) error {
	s.writes++
	if s.failSave == s.writes {
		return errStore
	}
	b, err := EncodeOwner(r)
	if err == nil {
		s.rows[OwnerPrefix+user] = b
	}
	return err
}

func (s *memoryOwnerStore) ReadLegacy(key string) ([]byte, bool, error) {
	if key == s.failRead {
		return nil, false, errStore
	}
	b, ok := s.rows[key]
	return b, ok, nil
}

func (s *memoryOwnerStore) RemoveLegacy(key string) error {
	if key == s.failDrop {
		return errStore
	}
	delete(s.rows, key)
	return nil
}

func legacyFixture(t *testing.T) *memoryOwnerStore {
	t.Helper()
	b, err := os.ReadFile("../../testdata/playback/legacy-rotated.json")
	if err != nil {
		t.Fatal(err)
	}
	s := &memoryOwnerStore{}
	if err := json.Unmarshal(b, &s.rows); err != nil {
		t.Fatal(err)
	}
	return s
}

func savedOwner(t *testing.T, s *memoryOwnerStore) OwnerRecord {
	t.Helper()
	r, found, err := s.LoadOwner("u")
	if !found || err != nil {
		t.Fatalf("load owner: found=%v err=%v", found, err)
	}
	return r
}

func TestImportLegacy_Interrupted(t *testing.T) {
	for _, tt := range []struct {
		name     string
		failSave int
		failDrop string
		remains  int
	}{
		{"destination", 1, "", 3},
		{"first delete", 0, "playback:u", 3},
		{"last delete", 0, "token:u", 1},
		{"cleanup result", 2, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := legacyFixture(t)
			before := maps.Clone(s.rows)
			s.failSave, s.failDrop = tt.failSave, tt.failDrop
			if err := ImportLegacy("u", s); !errors.Is(err, errStore) {
				t.Fatalf("import: %v", err)
			}
			r, found, err := s.LoadOwner("u")
			if err != nil || found == (tt.failSave == 1) || r.LegacyClean {
				t.Fatalf("import marker: found=%v clean=%v err=%v", found, r.LegacyClean, err)
			}
			remains := 0
			for key, original := range before {
				if b, ok := s.rows[key]; ok {
					remains++
					if !bytes.Equal(b, original) {
						t.Fatal("source overwritten")
					}
				}
			}
			if remains != tt.remains {
				t.Fatalf("source keys left: %d", remains)
			}
			s.failDrop = ""
			if found {
				r.Active.Login.Refresh = "rotated-again"
				if err := s.SaveOwner("u", r); err != nil {
					t.Fatal(err)
				}
			}
			if err := ImportLegacy("u", s); err != nil {
				t.Fatal(err)
			}
			r = savedOwner(t, s)
			want := "rotated"
			if found {
				want = "rotated-again"
			}
			if !r.LegacyClean || len(s.rows) != 1 || r.Active.Login.Refresh != want ||
				r.Active.Login.ExpiresAt != 9000 || r.Active.Login.ClientID != "app" || r.Active.Login.Seed != "seed" ||
				r.Active.Handle != "old-handle" || !r.Active.NeedsClear || r.Active.LastCard != nil ||
				r.RateUntilMs != 65000 || !slices.Equal(r.AttemptMs, []int64{50000, 58000}) {
				t.Fatal("import lost the rotation, cleanup handle or retry window")
			}
		})
	}
}

func TestImportLegacy_ReadFailureLeavesSource(t *testing.T) {
	for _, tt := range []struct {
		key, raw, failRead string
	}{
		{"playback:u", "null", ""},
		{"presence:u", `{"SessionToken":"","SessionToken":"old"}`, ""},
		{"token:u", `{"Seed":"seed","Refresh":null}`, ""},
		{"", "", "presence:u"},
	} {
		s := legacyFixture(t)
		if tt.key != "" {
			s.rows[tt.key] = json.RawMessage(tt.raw)
		}
		s.failRead = tt.failRead
		before := maps.Clone(s.rows)
		equal := func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }
		if err := ImportLegacy("u", s); err == nil || !maps.EqualFunc(s.rows, before, equal) || s.writes != 0 {
			t.Fatalf("failed read touched storage: key=%q err=%v", tt.key, err)
		}
	}
}

func TestImportLegacy_UnknownVersionLeavesSource(t *testing.T) {
	s := legacyFixture(t)
	encoded, err := EncodeOwner(OwnerRecord{Version: OwnerVersion, Imported: true})
	if err != nil {
		t.Fatal(err)
	}
	key := OwnerPrefix + "u"
	s.rows[key] = bytes.Replace(encoded, []byte(`"Version":2`), []byte(`"Version":3`), 1)
	before := maps.Clone(s.rows)
	equal := func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }
	err = ImportLegacy("u", s)
	if err == nil || !strings.Contains(err.Error(), "unsupported") || !maps.EqualFunc(s.rows, before, equal) || s.writes != 0 {
		t.Fatalf("unknown owner version touched source: %v", err)
	}
}

func TestImportLegacy_UnattributedHandle(t *testing.T) {
	s := legacyFixture(t)
	delete(s.rows, "token:u")
	if err := ImportLegacy("u", s); err == nil {
		t.Fatal("missing quarantine diagnostic")
	}
	r := savedOwner(t, s)
	if r.Active != nil || len(r.Retiring) != 1 || r.Retiring[0].Handle != "old-handle" ||
		r.Retiring[0].Pending != remove || r.Retiring[0].PossibleUntilMs != 0 {
		t.Fatal("unattributed handle escaped quarantine")
	}
}

func TestImportLegacy_BlankBearerKeepsCleanup(t *testing.T) {
	s := legacyFixture(t)
	s.rows["token:u"] = bytes.Replace(s.rows["token:u"], []byte(`"prior"`), []byte(`" \t"`), 1)
	if err := ImportLegacy("u", s); err != nil {
		t.Fatal(err)
	}
	b := savedOwner(t, s).Active
	if b == nil || b.Login.Refresh != "rotated" || b.Login.Access != "" || !b.NeedsClear || b.Handle != "old-handle" {
		t.Fatal("blank bearer lost a rotation or its cleanup handle")
	}
}

func TestImportLegacy_UsedTokenSurvivesInterruptedRetirement(t *testing.T) {
	for _, row := range []struct{ name, presence string }{
		{"token only", ""},
		{"old clear still present", `{"SessionToken":"","PublishedSeq":1}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := legacyFixture(t)
			delete(s.rows, "playback:u")
			if row.presence == "" {
				delete(s.rows, "presence:u")
			} else {
				s.rows["presence:u"] = json.RawMessage(row.presence)
			}
			if err := ImportLegacy("u", s); err == nil {
				t.Fatal("missing legacy create diagnostic")
			}
			b := savedOwner(t, s).Active
			if b == nil || b.Login.Refresh != "rotated" || b.Pending != create {
				t.Fatal("interrupted retirement lost its rotation or allowed a create")
			}
		})
	}
}

func TestListenerKey_PreservesVerbatimName(t *testing.T) {
	key, err := ListenerKey(OwnerPrefix, " User:1 ")
	if key != "v2:owner: User:1 " || err != nil {
		t.Fatalf("key=%q err=%v", key, err)
	}
	if _, err := ListenerKey(OwnerPrefix, strings.Repeat("é", 126)); err == nil {
		t.Fatal("oversized key accepted")
	}
}
