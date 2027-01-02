package api

import "testing"

// A copy of a session's bootstrap record shares nothing with the stored one, so
// a caller cannot edit what the launch recorded.
func TestSessionCopyDoesNotShareTheBootstrapRecord(t *testing.T) {
	t.Parallel()
	s := NewStore()
	boot := &SessionBootstrap{
		Outcome: BootstrapDegraded,
		Steps:   []BootstrapStep{{Name: "trust", Outcome: BootstrapDegraded}},
		Lost:    []string{"trust"},
	}
	sess := &Session{Name: "a", Workspace: "ws", Team: "t", Role: "r", State: SessionRunning, Bootstrap: boot}
	if err := s.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	edit := func(b *SessionBootstrap) {
		b.Outcome = BootstrapDone
		b.Steps[0].Name = "edited"
		b.Lost[0] = "edited"
	}
	unchanged := func(who string) {
		t.Helper()
		got, _ := s.GetSession(sess.Key())
		b := got.Bootstrap
		if b == nil || b.Outcome != BootstrapDegraded || b.Steps[0].Name != "trust" || b.Lost[0] != "trust" {
			t.Errorf("%s edit reached the store: %+v", who, b)
		}
	}

	edit(boot)
	unchanged("the creator's")

	got, _ := s.GetSession(sess.Key())
	edit(got.Bootstrap)
	unchanged("a reader's")
}
