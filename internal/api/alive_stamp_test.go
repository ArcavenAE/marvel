package api

import (
	"path/filepath"
	"testing"
	"time"
)

// RB3 of docs/design/resume-on-boot.md: the alive stamp is stored as a one-key
// record and survives a reload, so a later start can read when the daemon last
// ran.
func TestAliveStampRoundTripsAndSurvivesAReload(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	at := time.Date(2026, 12, 10, 3, 4, 5, 123456789, time.UTC)

	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt #1: %v", err)
	}
	if _, ok, err := s1.AliveStamp(); err != nil || ok {
		t.Fatalf("fresh store: AliveStamp ok=%v err=%v, want no stamp", ok, err)
	}
	if err := s1.PersistAliveStamp(at); err != nil {
		t.Fatalf("PersistAliveStamp: %v", err)
	}
	if got, ok, err := s1.AliveStamp(); err != nil || !ok || !got.Equal(at) {
		t.Errorf("AliveStamp = %v ok=%v err=%v, want %v", got, ok, err, at)
	}
	if err := s1.CloseBolt(); err != nil {
		t.Fatalf("CloseBolt: %v", err)
	}

	s2 := NewStore()
	if err := s2.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt #2: %v", err)
	}
	t.Cleanup(func() { _ = s2.CloseBolt() })
	if got, ok, err := s2.AliveStamp(); err != nil || !ok || !got.Equal(at) {
		t.Errorf("AliveStamp after reload = %v ok=%v err=%v, want %v", got, ok, err, at)
	}
}

// With bolt not open there is nothing to read and nothing to save: the write
// refuses, as the suspend record's does.
func TestAliveStampRefusesWithoutBolt(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := s.PersistAliveStamp(time.Now().UTC()); err == nil {
		t.Error("PersistAliveStamp with no bolt = nil, want an error")
	}
	if _, ok, err := s.AliveStamp(); ok || err != nil {
		t.Errorf("AliveStamp with no bolt: ok=%v err=%v, want no stamp and no error", ok, err)
	}
}
