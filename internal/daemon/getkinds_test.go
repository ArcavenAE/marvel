package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// handleGet answers every kind in the table that the get RPC reads, and
// nothing outside it: a name that is not a kind, and a kind another RPC reads,
// get the unknown-kind error, which names every valid kind.
func TestHandleGetAnswersTableKinds(t *testing.T) {
	d := newHandlerDaemon(t)
	for _, k := range daemonrpc.GetKinds {
		if k.Method != daemonrpc.MethodGet {
			continue
		}
		for _, name := range append([]string{k.Name}, k.Aliases...) {
			resp := d.handleGet(mustMarshal(t, map[string]string{"resource_type": name}))
			if resp.Error != "" {
				t.Errorf("get %s: %s, want an answer for a table kind", name, resp.Error)
			}
		}
	}
	for _, name := range []string{"pods", "vitals", ""} {
		resp := d.handleGet(mustMarshal(t, map[string]string{"resource_type": name}))
		if !strings.Contains(resp.Error, "unknown resource type") {
			t.Errorf("get %q: error %q, want unknown resource type", name, resp.Error)
			continue
		}
		for _, valid := range daemonrpc.GetKindNames() {
			if !strings.Contains(resp.Error, valid) {
				t.Errorf("get %q: error %q does not name the valid kind %q", name, resp.Error, valid)
			}
		}
	}
}
