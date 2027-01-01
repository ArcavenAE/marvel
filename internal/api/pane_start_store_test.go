package api

import (
	"path/filepath"
	"testing"
)

// The pane start a session was saved with is there after the store is reopened.
func TestPaneStartSurvivesAStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	first := NewStore()
	if err := first.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := first.CreateWorkspace(&Workspace{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := first.CreateSession(&Session{
		Name: "agent-0", Workspace: "demo", Team: "squad", Role: "worker",
		PID: 100, PanePIDStart: "darwin:1.000002",
	}); err != nil {
		t.Fatal(err)
	}
	if err := first.CloseBolt(); err != nil {
		t.Fatal(err)
	}

	second := NewStore()
	if err := second.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.CloseBolt() })
	got, err := second.GetSession("demo/agent-0")
	if err != nil {
		t.Fatal(err)
	}
	if got.PanePIDStart != "darwin:1.000002" {
		t.Errorf("PanePIDStart = %q after reopen", got.PanePIDStart)
	}
}
