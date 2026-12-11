package api

import (
	"path/filepath"
	"testing"
	"time"
)

// RB2 of docs/design/resume-on-boot.md: the carried prior posture is stored with
// the team, so a second daemon start can read it.
func TestPriorPostureSurvivesAReload(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt #1: %v", err)
	}
	if err := s1.CreateWorkspace(&Workspace{Name: "demo", CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := s1.CreateTeam(&Team{
		Name: "crew", Workspace: "demo", Generation: 1, CreatedAt: at,
		Roles: []Role{{Name: "worker", Replicas: 1, Runtime: Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s1.UpdateTeam("demo/crew", func(live *Team) error {
		live.PriorPosture = &PriorPosture{Posture: PostureConverge, Source: PostureSourceOperator, SetAt: at}
		return nil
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
	got, err := s2.GetTeam("demo/crew")
	if err != nil {
		t.Fatal(err)
	}
	if got.PriorPosture == nil || got.PriorPosture.Posture != PostureConverge ||
		got.PriorPosture.Source != PostureSourceOperator || !got.PriorPosture.SetAt.Equal(at) {
		t.Errorf("PriorPosture after reload = %+v, want converge from operator at %v", got.PriorPosture, at)
	}
}
