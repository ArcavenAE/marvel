package team

import (
	"errors"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A health restart of a definition role that cannot make its new seat keeps the
// old one, and asks again. The create is stood in for here.
func TestHealthRestartKeepsTheOldSeatWhileNoneCanBeMade(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	f.ctrl.seats.create = func(*api.Session) error { return errors.New("start refused") }
	f.sicken(seats[0].Key())
	f.passes(3)
	f.kept(seats[0])

	f.ctrl.seats.create = nil
	f.restarted(seats[0])
	if n := f.restarts(); n != 1 {
		t.Errorf("restarts counted = %d, want 1", n)
	}
}
