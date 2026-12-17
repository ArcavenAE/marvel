package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

const bearerEnvSentinel = "SENTINEL-not-a-real-token"

// An apply that carries a literal credential in env stores nothing.
func TestApplyRPCRefusesALiteralBearerInEnv(t *testing.T) {
	d := newHandlerDaemon(t)
	logs := captureLog(t)
	manifest := "[workspace]\nname = \"ws\"\n[[team]]\nname = \"crew\"\n[[team.role]]\nname = \"worker\"\nreplicas = 0\n[team.role.runtime]\nimage = \"claude\"\ncommand = \"/bin/sleep\"\n[team.role.runtime.env]\nANTHROPIC_API_KEY = \"" + bearerEnvSentinel + "\"\n"
	resp := d.handleApply(mustMarshal(t, daemonrpc.ApplyParams{ManifestData: []byte(manifest)}))
	if !strings.Contains(resp.Error, "ANTHROPIC_API_KEY") {
		t.Errorf("apply error = %q, want a refusal naming the key", resp.Error)
	}
	if strings.Contains(resp.Error, bearerEnvSentinel) || strings.Contains(logs.String(), bearerEnvSentinel) {
		t.Error("the value reached the error or the log")
	}
	for _, team := range d.store.ListTeams() {
		t.Errorf("team %s was stored", team.Key())
	}
}

// An ad-hoc run takes its env from the caller, so it is refused on its own.
func TestRunRefusesALiteralBearerInEnv(t *testing.T) {
	d := newHandlerDaemon(t)
	logs := captureLog(t)
	resp := d.handleRun(mustMarshal(t, daemonrpc.RunParams{
		RuntimeCommand: "/nonexistent/claude",
		Env:            map[string]string{"OPENAI_API_KEY": bearerEnvSentinel},
	}))
	if !strings.Contains(resp.Error, "run refused") || !strings.Contains(resp.Error, "OPENAI_API_KEY") {
		t.Errorf("run error = %q, want a refusal naming the key", resp.Error)
	}
	if strings.Contains(resp.Error, bearerEnvSentinel) || strings.Contains(logs.String(), bearerEnvSentinel) {
		t.Error("the value reached the error or the log")
	}
	for _, s := range d.store.ListSessions() {
		t.Errorf("session %s was recorded", s.Key())
	}
}
