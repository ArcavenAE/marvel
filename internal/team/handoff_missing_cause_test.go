package team

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// The supervisor's handoff-missing text says why the seat was asked. On a role
// that declares max age, only a max-age request may say the seat passed it.
func TestTheHandoffMissingTextNamesTheCauseThatAsked(t *testing.T) {
	role := maxAgeRole(t.TempDir())
	team := &api.Team{Workspace: "ws", Name: "squad"}
	sess := api.Session{Workspace: "ws", Team: "squad", Role: testShiftRole, Name: "squad-worker-g1-0"}
	seat := "handoff-missing: seat ws/squad-worker-g1-0 in ws/squad role worker "
	for cause, want := range map[string]string{
		api.ShiftTriggerMaxAge:          "passed max age " + testMaxAge.String(),
		api.ShiftTriggerContextPressure: "had a context nearly full",
		api.HandoffCauseHibernate:       "was asked to write its handoff for a hibernate",
		api.HandoffCauseBusRepaired:     "had its bus credential repaired",
		api.HandoffCauseManual:          "was asked by an operator to write its handoff for a shift",
	} {
		env, _ := handoffMissingEnvelope(team, &role, sess, api.ShiftRequest{Cause: cause, RequestedAt: listEpoch}, listEpoch)
		if text, _ := env.Content.Data.(string); !strings.HasPrefix(text, seat+want+", asked ") {
			t.Errorf("cause %s: text = %q, want %q after the seat", cause, text, want)
		}
	}
}
