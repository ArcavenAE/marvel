package api

import (
	"path/filepath"
	"testing"
	"time"
)

// S1 of the secret file lifecycle: the recorded paths are stored with the
// session, so a restarted daemon still knows where a seat's files are.
func TestSecretPathsSurviveAReload(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	at := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	tokenPath := "/run/launch-secrets/0123456789abcdef0123456789abcdef"
	passPath := "/run/launch-secrets/fedcba9876543210fedcba9876543210"

	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt #1: %v", err)
	}
	if err := s1.CreateSession(&Session{
		Name: "worker-g1-0", Workspace: "demo", Team: "crew", Role: "worker",
		State: SessionRunning, CreatedAt: at, TokenPath: tokenPath, PassPath: passPath,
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
	if got.TokenPath != tokenPath || got.PassPath != passPath {
		t.Errorf("paths after reload = %q, %q; want %q, %q", got.TokenPath, got.PassPath, tokenPath, passPath)
	}
}
