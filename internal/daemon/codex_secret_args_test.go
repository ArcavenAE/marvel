package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// An ad-hoc run takes its args from the caller, not from a manifest, so it is
// refused on its own. The command does not exist, so nothing real can start.
func TestRunRefusesSecretBearingCodexArgs(t *testing.T) {
	d := newHandlerDaemon(t)
	const sentinel = "SENTINEL-not-a-real-token"
	resp := d.handleRun(mustMarshal(t, daemonrpc.RunParams{
		RuntimeCommand: "/nonexistent/codex",
		RuntimeArgs:    []string{"--config=mcp_servers.x.bearer_token=" + sentinel},
	}))
	if !strings.Contains(resp.Error, "mcp_servers.x.bearer_token") {
		t.Errorf("run error = %q, want a refusal naming the key", resp.Error)
	}
	if strings.Contains(resp.Error, sentinel) {
		t.Error("run error carries the value")
	}
	for _, s := range d.store.ListSessions() {
		t.Errorf("session %s was recorded", s.Key())
	}
}
