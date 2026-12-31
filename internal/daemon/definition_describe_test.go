package daemon

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// The schedule clock stands still for a role with a definition, so describe
// has to say why it does not run.
func TestDescribeTeamSaysWhyAScheduledRoleWithADefinitionDoesNotRun(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, heldManifest); resp.Error != "" {
		t.Fatalf("setup apply: %s", resp.Error)
	}
	if err := d.store.UpdateTeam("hheld/crew", func(live *api.Team) error {
		live.Roles[0].Definition = "role/builder"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	desc, err := d.describeTeam("hheld/crew")
	if err != nil {
		t.Fatal(err)
	}
	if !hasCondition(desc, "Definition", "job", "no spawn log is set") {
		t.Errorf("conditions = %+v, want a Definition condition for job saying no spawn log is set", desc.Conditions)
	}
}
