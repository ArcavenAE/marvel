package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// failover.clear ends a fault (design sections 2.2 and 4).
func TestClearEndsAFaultAndSaysWhatTheOverrideDeclared(t *testing.T) {
	t.Parallel()
	for name, override := range map[string]bool{"with an override": true, "with no override": false} {
		d := failoverDaemon(t)
		if err := d.store.PutFailoverMove(&api.FailoverMove{
			Workspace: "demo", Policy: "alpha-off-ultra", From: "ultra-a", To: "ultra-b",
			State: api.FailoverMoveFault, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		if override {
			if err := d.store.PutFailoverOverride(&api.FailoverOverride{
				Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", Roles: []string{"builder"},
				From: "ultra-a", To: "ultra-b",
			}); err != nil {
				t.Fatal(err)
			}
			if err := d.store.CreateSession(&api.Session{
				Name: "alpha-builder-g2-0", Workspace: "demo", Team: "alpha", Role: "builder", State: api.SessionRunning,
			}); err != nil {
				t.Fatal(err)
			}
		}
		params := daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"}
		resp := d.handleFailoverClear(mustParams(t, params))
		if resp.Error != "" {
			t.Errorf("%s: clear: %s, want the fault ended", name, resp.Error)
		}
		p := d.store.ListFailovers()[0]
		if st := d.store.FailoverStateFor(p); st.Fault != "" || st.Current != "" {
			t.Errorf("%s: state after clear = %+v, want no fault and no override", name, st)
		}
		if override {
			out := string(resp.Result)
			for _, want := range []string{"builder", "ultra-b", "ultra-a", "next start"} {
				if !strings.Contains(out, want) {
					t.Errorf("%s: reply %s does not say %q", name, out, want)
				}
			}
		}
		// A second clear has nothing to end.
		if resp := d.handleFailoverClear(mustParams(t, params)); resp.Error == "" {
			t.Errorf("%s: a second clear succeeded, want an error", name)
		}
	}
}

func mustParams(t *testing.T, p daemonrpc.FailoverParams) []byte {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
