package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// A role that declares max-age may have several replicas (marvel#452): a max-age
// marker replaces only the seat it asked (docs/design/per-seat-replace.md), so
// `marvel scale` may take such a role above one, as apply may declare it there.
const scaleMaxAgeManifest = `
workspace:
  name: scalemax
teams:
  - name: crew
    roles:
      - name: aged
        replicas: 1
        runtime:
          command: sleep
          args: ["300"]
        shift:
          on: max-age
          max_age: 8h
      - name: pressured
        replicas: 1
        runtime:
          command: sleep
          args: ["300"]
        shift:
          on: context-pressure
          headroom_tokens: 5
          handoff: /tmp/handoffs/{session}.md
          handoff_marker: END HANDOFF
`

func storedReplicas(t *testing.T, d *Daemon, role string) int {
	t.Helper()
	team, err := d.store.GetTeam("scalemax/crew")
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	for _, r := range team.Roles {
		if r.Name == role {
			return r.Replicas
		}
	}
	t.Fatalf("role %s not found", role)
	return -1
}

func TestScaleAllowsMaxAgeRoleAboveOneReplica(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	resp := d.handleScale(mustMarshal(t, daemonrpc.ScaleParams{TeamKey: "scalemax/crew", Role: "aged", Replicas: 3}))
	if resp.Error != "" {
		t.Fatalf("scale a max-age role to 3: error = %q, want it allowed", resp.Error)
	}
	if got := storedReplicas(t, d, "aged"); got != 3 {
		t.Fatalf("stored replicas = %d after the scale, want 3", got)
	}
}

// The refusal that stays is the standing replacement (design D5): a max-age
// role is refused a scale while a replacement of the team stands, and the error
// names the replacement and not a max-age rule.
func TestScaleOfAMaxAgeRoleIsRefusedWhileAReplacementStands(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	r := seedStandingReplacement(t, d)
	resp := d.handleScale(mustMarshal(t, daemonrpc.ScaleParams{TeamKey: "scalemax/crew", Role: "aged", Replicas: 3}))
	if resp.Error == "" || !strings.Contains(resp.Error, "replacement") || !strings.Contains(resp.Error, r.Predecessor) || strings.Contains(resp.Error, "max-age") {
		t.Fatalf("scale of a max-age role with a replacement standing: error = %q, want a refusal naming the replacement of %s and no max-age rule", resp.Error, r.Predecessor)
	}
	if got := storedReplicas(t, d, "aged"); got != 1 {
		t.Fatalf("stored replicas = %d after a refused scale, want 1", got)
	}
}

func TestScaleAllowsMaxAgeRoleToZeroAndOneAndPressureRoleAboveOne(t *testing.T) {
	skipIfNoTmux(t)
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	for _, c := range []struct {
		role string
		n    int
	}{{"aged", 0}, {"aged", 1}, {"pressured", 2}} {
		if resp := d.handleScale(mustMarshal(t, daemonrpc.ScaleParams{TeamKey: "scalemax/crew", Role: c.role, Replicas: c.n})); resp.Error != "" {
			t.Fatalf("scale %s to %d: %s; want it allowed", c.role, c.n, resp.Error)
		}
		if got := storedReplicas(t, d, c.role); got != c.n {
			t.Fatalf("stored replicas for %s = %d, want %d", c.role, got, c.n)
		}
	}
}
