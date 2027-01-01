package main

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// get sessions marks a running seat whose bootstrap degraded, and no other.
func TestSessionTableMarksADegradedBootstrap(t *testing.T) {
	t.Parallel()
	row := func(state api.SessionState, outcome api.BootstrapOutcome) string {
		return renderSessionTable([]api.Session{{
			Name: "a", Workspace: "w", Team: "t", Role: "r", State: state,
			Bootstrap: &api.SessionBootstrap{Outcome: outcome},
		}})
	}
	if got := row(api.SessionRunning, api.BootstrapDegraded); !strings.Contains(got, "(bootstrap: degraded)") {
		t.Errorf("degraded row has no mark:\n%s", got)
	}
	for _, o := range []api.BootstrapOutcome{api.BootstrapDone, api.BootstrapNone, api.BootstrapElsewhere, api.BootstrapUnknown} {
		if got := row(api.SessionRunning, o); strings.Contains(got, "bootstrap:") {
			t.Errorf("%s row is marked:\n%s", o, got)
		}
	}
	for _, state := range []api.SessionState{api.SessionPending, api.SessionFailed, api.SessionSucceeded, api.SessionCrashed} {
		if got := row(state, api.BootstrapDegraded); strings.Contains(got, "bootstrap:") {
			t.Errorf("a %s seat is marked:\n%s", state, got)
		}
	}
}
