package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

func reviewMove(state string) *api.FailoverMove {
	return &api.FailoverMove{
		Workspace: "demo", Policy: "alpha-off-ultra", From: "ultra-a", To: "ultra-b",
		State: state, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour),
	}
}

// clear under the old policy's name ends a fault that blocks its successor.
func TestClearByTheOldNameFreesTheSuccessor(t *testing.T) {
	t.Parallel()
	d := failoverDaemon(t)
	if err := d.store.PutFailoverMove(reviewMove(api.FailoverMoveFault)); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", From: "ultra-a", To: "ultra-b"}); err != nil {
		t.Fatal(err)
	}
	old := d.store.ListFailovers()[0]
	next := old
	next.Name = "alpha-next"
	old.Enabled = false
	for _, p := range []*api.Failover{&old, &next} {
		if err := d.store.PutFailover(p); err != nil {
			t.Fatal(err)
		}
	}
	if st := d.store.FailoverStateFor(next); st.Fault == "" {
		t.Errorf("successor state = %+v, want the old policy's fault", st)
	}
	if resp := d.handleFailoverClear(mustParams(t, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"})); resp.Error != "" {
		t.Fatalf("clear by the old name: %s", resp.Error)
	}
	if st := d.store.FailoverStateFor(next); st.Fault != "" {
		t.Errorf("successor state after clear = %+v, want no fault", st)
	}
	if got := d.store.ListFailoverOverrides(); len(got) != 0 {
		t.Errorf("overrides after clear = %+v, want the replaced policy's removed", got)
	}
}

// The reply says what the override declared and what was removed, and claims
// no account for any seat.
func TestClearClaimsNoAccountForASeat(t *testing.T) {
	t.Parallel()
	d := failoverDaemon(t)
	if err := d.store.PutFailoverOverride(&api.FailoverOverride{
		Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", Roles: []string{"builder"}, From: "ultra-a", To: "ultra-b",
	}); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"builder", "helper"} {
		if err := d.store.CreateSession(&api.Session{Name: "alpha-" + role + "-g2-0", Workspace: "demo", Team: "alpha", Role: role, State: api.SessionRunning}); err != nil {
			t.Fatal(err)
		}
	}
	resp := d.handleFailoverClear(mustParams(t, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"}))
	out := string(resp.Result)
	for _, want := range []string{"override", "removed", "builder", "ultra-a", "ultra-b", "configuration in force"} {
		if !strings.Contains(out, want) {
			t.Errorf("reply %s does not say %q", out, want)
		}
	}
	for _, claim := range []string{"is on", "returns to", "alpha-helper-g2-0", "alpha-builder-g2-0"} {
		if strings.Contains(out, claim) {
			t.Errorf("reply %s claims %q of a seat it did not look up", out, claim)
		}
	}
}
