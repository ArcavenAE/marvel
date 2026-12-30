package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

const bearerEnvSentinel = "SENTINEL-not-a-real-token"

// An apply that carries a literal credential in env stores nothing.
func TestApplyRPCRefusesALiteralBearerInEnv(t *testing.T) {
	d := newHandlerDaemon(t)
	state := filepath.Join(t.TempDir(), "state.db")
	if err := d.store.OpenBolt(state); err != nil {
		t.Fatal(err)
	}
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
	// The state file holds no copy either. The control shows the scan can see
	// an env value that was stored.
	const control = "CONTROL-env-value"
	ok := strings.NewReplacer("ANTHROPIC_API_KEY", "EDITOR", bearerEnvSentinel, control).Replace(manifest)
	if resp := d.handleApply(mustMarshal(t, daemonrpc.ApplyParams{ManifestData: []byte(ok)})); resp.Error != "" {
		t.Fatalf("control apply: %s", resp.Error)
	}
	if err := d.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(control)) {
		t.Fatal("the control value is not in the state file, so the scan proves nothing")
	}
	if bytes.Contains(b, []byte(bearerEnvSentinel)) {
		t.Error("the state file holds the value")
	}
}

// An ad-hoc run takes its env from the caller, so it is refused on its own.
func TestRunRefusesALiteralBearerInEnv(t *testing.T) {
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_ACCESS_TOKEN"} {
		t.Run(key, func(t *testing.T) { runRefusesBearer(t, key) })
	}
}

func runRefusesBearer(t *testing.T, key string) {
	d := newHandlerDaemon(t)
	logs := captureLog(t)
	resp := d.handleRun(mustMarshal(t, daemonrpc.RunParams{
		RuntimeCommand: "/nonexistent/claude",
		Env:            map[string]string{key: bearerEnvSentinel},
	}))
	if !strings.Contains(resp.Error, "run refused") || !strings.Contains(resp.Error, key) {
		t.Errorf("run error = %q, want a refusal naming the key", resp.Error)
	}
	if strings.Contains(resp.Error, bearerEnvSentinel) || strings.Contains(logs.String(), bearerEnvSentinel) {
		t.Error("the value reached the error or the log")
	}
	for _, s := range d.store.ListSessions() {
		t.Errorf("session %s was recorded", s.Key())
	}
}
