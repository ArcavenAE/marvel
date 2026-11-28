package api

import (
	"path/filepath"
	"testing"
	"time"
)

// S2 of the secret file lifecycle: the written hash and the fingerprint are
// stored with the session, so a restarted daemon compares against what the
// launch wrote.
func TestWrittenHashAndFingerprintSurviveAReload(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	at := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	fp := FileStat{Dev: 1, Ino: 100, Size: 64, Mode: 0o100600, UID: 501, MtimeNs: 5, CtimeNs: 7}

	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt #1: %v", err)
	}
	if err := s1.CreateSession(&Session{
		Name: "worker-g1-0", Workspace: "demo", Team: "crew", Role: "worker",
		State: SessionRunning, CreatedAt: at,
		TokenFileHash: "aa", TokenFileStat: fp, PassFileHash: "bb", PassFileStat: fp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s1.CloseBolt(); err != nil {
		t.Fatalf("CloseBolt: %v", err)
	}

	s2 := NewStore()
	if err := s2.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt #2: %v", err)
	}
	t.Cleanup(func() { _ = s2.CloseBolt() })
	got, err := s2.GetSession("demo/worker-g1-0")
	if err != nil {
		t.Fatal(err)
	}
	if got.TokenFileHash != "aa" || got.PassFileHash != "bb" || got.TokenFileStat != fp || got.PassFileStat != fp {
		t.Errorf("after reload: %q %q %+v %+v; want the values stored", got.TokenFileHash, got.PassFileHash, got.TokenFileStat, got.PassFileStat)
	}
}
