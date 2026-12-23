package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// An ad-hoc run takes its env from the caller, so its keys are checked there.
func TestRunValidatesDeclaredEnvKeys(t *testing.T) {
	for _, key := range []string{"", "1A", " A", "A tail", "A-tail", "A.tail", "A:tail", "A=tail"} {
		d := newHandlerDaemon(t)
		logs := captureLog(t)
		resp := d.handleRun(mustMarshal(t, daemonrpc.RunParams{
			RuntimeCommand: "/nonexistent/claude",
			Env:            map[string]string{key: "v"},
		}))
		if !strings.Contains(resp.Error, "run refused") || !strings.Contains(resp.Error, "variable name") {
			t.Errorf("%q: run error = %q, want a refusal that says it is not a variable name", key, resp.Error)
		}
		if strings.Contains(resp.Error, "tail") || strings.Contains(logs.String(), "tail") {
			t.Errorf("%q: more than the leading name characters reached the error or the log", key)
		}
		for _, s := range d.store.ListSessions() {
			t.Errorf("%q: session %s was recorded", key, s.Key())
		}
	}
}
