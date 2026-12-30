package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// A held role starts nothing, so a scale-down would end sessions that nothing
// could bring back.
func TestScaleDownOfAHeldRoleIsRefusedByName(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	if err := d.store.UpdateTeam("scalemax/crew", func(tm *api.Team) error {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp := d.handleScale(mustMarshal(t, daemonrpc.ScaleParams{TeamKey: "scalemax/crew", Role: "aged", Replicas: 0}))
	if !strings.Contains(resp.Error, "aged") || !strings.Contains(resp.Error, "Library") {
		t.Errorf("scale down of a held role: error = %q, want a refusal naming aged and Library", resp.Error)
	}
	if got := storedReplicas(t, d, "aged"); got != 1 {
		t.Errorf("stored replicas = %d after a refused scale, want 1", got)
	}
}
