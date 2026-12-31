package team

import (
	"errors"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A health restart of a definition role ends the old seat only after the start
// call returned without error. The start is stood in for here; the tests over
// the real session manager are in definition_start_first_test.go.
func TestHealthRestartEndsTheOldSeatOnlyAfterAStart(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	startErr := errors.New("start refused")
	f.ctrl.seats.spawn = func(*api.Session) error { return startErr }

	f.sicken(seats[0].Key())
	f.passes(3)
	f.kept(seats[0])

	startErr = nil
	if !f.passUntil(func() bool { return len(f.seats()) == 0 }) {
		t.Fatalf("seats = %v, want the old seat ended once a start worked", keysOf(f.seats()))
	}
	if n := f.restarts(); n != 1 {
		t.Errorf("restarts counted = %d, want 1", n)
	}
}
