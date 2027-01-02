package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A running move and a done one carry no detail, and are still shown with the
// account each role is on.
func TestPrintFailoversShowsARunningAndADoneMove(t *testing.T) {
	for state, want := range map[string][]string{
		api.FailoverMoveRunning: {"last move running", "on ultra-b: builder", "on ultra-a: supervisor"},
		api.FailoverMoveDone:    {"last move done", "on ultra-b: builder, supervisor"},
	} {
		m := &api.FailoverMove{
			Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", From: "ultra-a", To: "ultra-b",
			Roles: []string{"builder", "supervisor"}, Moved: []string{"builder"}, State: state,
		}
		if state == api.FailoverMoveDone {
			m.Moved = m.Roles
		}
		data, err := json.Marshal([]api.FailoverView{{
			Failover: api.Failover{Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: api.FailoverModeEnabled, Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin},
			Move:     m,
		}})
		if err != nil {
			t.Fatal(err)
		}
		out := captureStdout(t, func() {
			if err := printFailovers(data); err != nil {
				t.Fatal(err)
			}
		})
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: output lacks %q:\n%s", state, w, out)
			}
		}
	}
}
