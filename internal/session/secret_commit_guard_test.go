package session

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// relaunched replaces the stored record with one for the same key that names
// new files, the way a relaunch under the same session name does.
func relaunched(t *testing.T, mgr *Manager, key string) {
	t.Helper()
	if err := mgr.store.UpdateSession(key, func(s *api.Session) error {
		s.TokenPath = s.TokenPath + "-new"
		s.PassPath = s.PassPath + "-new"
		s.TokenFileHash, s.PassFileHash = "", ""
		s.TokenFileStat, s.PassFileStat = api.FileStat{}, api.FileStat{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestACommitFromAnOldIncarnationDoesNotStampARelaunchWithTheSameKey(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, _ := storedS1Record(t, mgr)
	old := rec // the copy a restore holds while the seat is relaunched
	old.TokenFileHash, old.PassFileHash = "old-token-hash", "old-pass-hash"
	old.TokenFileStat = api.FileStat{Ino: 11, Size: 1}
	old.PassFileStat = api.FileStat{Ino: 12, Size: 1}
	relaunched(t, mgr, rec.Key())

	mgr.commitWritten(&old, true, true)

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.TokenFileHash != "" || got.PassFileHash != "" {
		t.Errorf("relaunched record carries the old incarnation's hashes: token %q, password %q", got.TokenFileHash, got.PassFileHash)
	}
	if !got.TokenFileStat.IsZero() || !got.PassFileStat.IsZero() {
		t.Errorf("relaunched record carries the old incarnation's fingerprints: token %+v, password %+v", got.TokenFileStat, got.PassFileStat)
	}
}

func TestACommitForTheSameFilesStillLands(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, _ := storedS1Record(t, mgr)
	cp := rec
	cp.TokenFileHash, cp.TokenFileStat = "token-hash", api.FileStat{Ino: 21, Size: 2}

	mgr.commitWritten(&cp, true, false)

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.TokenFileHash != "token-hash" || got.TokenFileStat != cp.TokenFileStat {
		t.Errorf("token record = %q %+v, want the committed pair", got.TokenFileHash, got.TokenFileStat)
	}
}

// The adopt path writes one file from a copy read earlier, so the copy's fields
// for the other file can be stale.
func TestACommitOfTheTokenLeavesThePasswordRecordAlone(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, _ := storedS1Record(t, mgr)
	if err := mgr.store.UpdateSession(rec.Key(), func(s *api.Session) error {
		s.PassFileHash, s.PassFileStat = "live-pass-hash", api.FileStat{Ino: 31, Size: 3}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cp := rec // read before the live password record was set
	cp.TokenFileHash, cp.TokenFileStat = "token-hash", api.FileStat{Ino: 32, Size: 3}

	mgr.commitWritten(&cp, true, false)

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.PassFileHash != "live-pass-hash" || got.PassFileStat.Ino != 31 {
		t.Errorf("password record = %q %+v, want it untouched by a token commit", got.PassFileHash, got.PassFileStat)
	}
}

func TestACommitOfThePasswordLeavesTheTokenRecordAlone(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, _ := storedS1Record(t, mgr)
	if err := mgr.store.UpdateSession(rec.Key(), func(s *api.Session) error {
		s.TokenFileHash, s.TokenFileStat = "live-token-hash", api.FileStat{Ino: 41, Size: 4}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cp := rec
	cp.PassFileHash, cp.PassFileStat = "pass-hash", api.FileStat{Ino: 42, Size: 4}

	mgr.commitWritten(&cp, false, true)

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.TokenFileHash != "live-token-hash" || got.TokenFileStat.Ino != 41 {
		t.Errorf("token record = %q %+v, want it untouched by a password commit", got.TokenFileHash, got.TokenFileStat)
	}
	if got.PassFileHash != "pass-hash" {
		t.Errorf("PassFileHash = %q, want the committed hash", got.PassFileHash)
	}
}

func TestTheBackfillDoesNotStampARelaunchWithTheSameKey(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, _ := storedS1Record(t, mgr) // the copy a backfill pass holds
	relaunched(t, mgr, rec.Key())

	if mgr.backfillOne(rec) {
		t.Error("backfillOne reported a fill for a record whose files changed")
	}

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.TokenFileHash != "" || got.PassFileHash != "" || !got.TokenFileStat.IsZero() || !got.PassFileStat.IsZero() {
		t.Errorf("relaunched record was stamped from the old incarnation: %+v", got)
	}
}
