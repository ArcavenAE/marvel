package session

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// Every minted token is dated, not only one that replaces a revoked one.
func TestALaunchDatesItsToken(t *testing.T) {
	mgr, _, store := startManager(t)
	sess := startSession()
	sess.Generation = 5
	got := created(t, mgr, store, sess)
	if got.HeartbeatIssuedAt.IsZero() || got.HeartbeatGeneration != 5 {
		t.Errorf("issued %v at generation %d, want a time and generation 5", got.HeartbeatIssuedAt, got.HeartbeatGeneration)
	}
}

// A saved start belongs to the pid it was saved with. When the pane now has
// another one and the second read fails, keeping it would pair the two wrongly.
func TestAdoptionKeepsNoStartOfAnotherPID(t *testing.T) {
	mgr, d, store := startManager(t)
	got := created(t, mgr, store, startSession())
	if err := store.UpdateSession(got.Key(), func(s *api.Session) error {
		s.PID, s.PanePIDStart = got.PID+1000, "saved"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mgr.driver = unreadDriver{d}

	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}

	if s := stored(t, store, got.Key()); s.PID != got.PID || s.PanePIDStart != "" {
		t.Errorf("pid %d with start %q, want pid %d with none", s.PID, s.PanePIDStart, got.PID)
	}
}
