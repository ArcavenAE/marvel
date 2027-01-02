package api

import (
	"path/filepath"
	"testing"
)

func TestTheBlockedRecordIsGoneAfterARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	first := NewStore()
	if err := first.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := first.CreateSession(&Session{
		Name: "a", Workspace: "ws", Team: "t", Role: "r",
		Blocked: &Blocked{Causes: []BlockedCause{{Kind: BlockedDialog, Source: BlockedFromScreen, Reason: "trust"}}},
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
	s, err := second.GetSession("ws/a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Blocked != nil {
		t.Fatalf("blocked = %+v after a restart, want none", s.Blocked)
	}
}
