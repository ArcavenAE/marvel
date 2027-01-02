package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A fault off the primary leaves every role there once clear takes the
// override away, whether or not one had moved.
func TestAFaultOffThePrimaryNamesTheRolesToShift(t *testing.T) {
	x := newRunFixture(t)
	onSecondAccount(t, x, map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"})
	x.f.missing = true
	x.offerFrom("ultra-b", "ultra-c", 3)
	m := theMove(t, x)
	if m.State != api.FailoverMoveFault || len(m.Moved) != 0 {
		t.Fatalf("state = %s, moved = %v, want a fault with no role moved", m.State, m.Moved)
	}
	for _, want := range []string{"marvel shift demo/alpha --role builder", "marvel shift demo/alpha --role supervisor", "one at a time"} {
		if !strings.Contains(m.Detail, want) {
			t.Errorf("detail lacks %q: %q", want, m.Detail)
		}
	}
}

// A person's stop is honoured while the move waits on another shift with no
// role in hand.
func TestAStopIsHonouredWhileAnotherShiftBlocks(t *testing.T) {
	x := newRunFixture(t)
	for range 8 {
		if x.run(1); len(theMove(t, x).Moved) == 1 {
			break
		}
	}
	setPhase(t, x, api.ShiftLaunching)
	x.run(2)
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(2)
	if m := theMove(t, x); m.State != api.FailoverMoveStopped {
		t.Errorf("state = %s, detail = %q, want stopped", m.State, m.Detail)
	}
}
