package daemon

import (
	"encoding/json"
	"strings"
	"testing"
)

// An apply runs the write_paths refusals before anything is stored.
func TestApplyRefusesABadWritePath(t *testing.T) {
	d := newHandlerDaemon(t)
	manifest := `[workspace]
name = "w"
[[team]]
name = "crew"
  [[team.role]]
  name = "rev"
  replicas = 0
  write_paths = ["a/../b"]
    [team.role.runtime]
    image = "generic"
    command = "/bin/sh"
`
	params, err := json.Marshal(map[string]any{"manifest_data": []byte(manifest)})
	if err != nil {
		t.Fatal(err)
	}
	resp := d.handleApply(params)
	if !strings.Contains(resp.Error, "write_paths") {
		t.Errorf("error %q does not name write_paths", resp.Error)
	}
	if teams := d.store.ListTeams(); len(teams) != 0 {
		t.Errorf("a refused apply committed %d teams", len(teams))
	}
}
