package session

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// An account may move a seat off the backend its role declares. The launch says
// so in one line, naming the seat, both backends and the account, and no value
// from the account env.
func TestAnAccountThatMovesTheBackendIsLogged(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		resolves string
	}{
		{"own selector false", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "false"}, "default"},
		{"own selector zero", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "0"}, "default"},
		{"another selector on", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1"}, "vertex"},
		{"backend left alone", map[string]string{"CLAUDE_CONFIG_DIR": "/logins/b"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mgr := backendManager(t)
			env := map[string]string{"AWS_PROFILE": "a-value-not-for-the-log"}
			for k, v := range tc.env {
				env[k] = v
			}
			if err := mgr.store.PutAccount(&api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: env}); err != nil {
				t.Fatalf("put account: %v", err)
			}
			putOverride(t, mgr)
			var buf bytes.Buffer
			log.SetOutput(&buf)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			sess := launchedBackendSeat(t, mgr)
			log.SetOutput(os.Stderr)

			var lines []string
			for _, line := range strings.Split(buf.String(), "\n") {
				if strings.Contains(line, sess.Key()) && strings.Contains(line, "declares backend") {
					lines = append(lines, line)
				}
			}
			if tc.resolves == "" {
				if len(lines) != 0 {
					t.Errorf("logged %q, want nothing", lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("lines = %q, want one", lines)
			}
			for _, want := range []string{"declares backend bedrock", "resolves to " + tc.resolves, "account acct-b"} {
				if !strings.Contains(lines[0], want) {
					t.Errorf("line %q lacks %q", lines[0], want)
				}
			}
			if strings.Contains(lines[0], "a-value-not-for-the-log") {
				t.Errorf("the line carries an account value: %q", lines[0])
			}
		})
	}
}
