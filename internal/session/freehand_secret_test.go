package session

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// SeatSecretName answers which variable a need maps to, without the value.
func (f fakeSecrets) SeatSecretName(need string) (string, bool) {
	s, ok := f[need]
	return s.name, ok
}

// wrapFreehandSecrets hands over the secrets of a freehand seat whose command
// reads its own key.
func wrapFreehandSecrets(t *testing.T, needs ...string) (command, note, fifos string) {
	t.Helper()
	return wrapFreehandSecretsWait(t, 5*time.Second, needs...)
}

// wrapFreehandSecretsWait is wrapFreehandSecrets with the hand-over wait named.
func wrapFreehandSecretsWait(t *testing.T, wait time.Duration, needs ...string) (command, note, fifos string) {
	t.Helper()
	mgr := NewManager(api.NewStore(), nil)
	mgr.SeatSecrets = fakeSecrets{
		"bedrock": {"AWS_BEARER_TOKEN_BEDROCK", "stand-in"},
		"bd":      {"BEADS_DOLT_PASSWORD", "stand-in"},
	}
	mgr.SeatSecretDir, mgr.SeatSecretWait = t.TempDir(), wait
	finishHandOvers(t, mgr.SeatSecretDir)
	rt := api.Runtime{Name: "freehand", Command: "wrapper", Freehand: &api.FreehandRuntime{KeySource: api.FreehandKeyCommand}}
	sess := &api.Session{Name: "seat-g1-0", Workspace: "w", Runtime: rt}
	plan := &launchPlan{command: "true"}
	mgr.wrapSeatSecrets(sess, api.Role{Name: "seat", Runtime: rt, SeatSecrets: needs}, plan)
	return plan.command, sess.SecretNote, mgr.SeatSecretDir
}

func TestFreehandRoleNamesOneKeySource(t *testing.T) {
	t.Parallel()
	command, note, fifos := wrapFreehandSecrets(t, "bd", "bedrock")
	var errOut strings.Builder
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Stderr = &errOut
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 78 || errOut.String() != "marvel: freehand launch refused: key-source\n" {
		t.Errorf("launch ran with %v, stderr %q; want exit 78, key-source", err, errOut.String())
	}
	if note == "" {
		t.Error("the session records no note of the refusal")
	}
	if made, err := os.ReadDir(fifos); err != nil || len(made) != 0 {
		t.Errorf("%d hand-overs made (%v), want none", len(made), err)
	}
}

func TestFreehandCommandKeySourceKeepsOtherSecrets(t *testing.T) {
	t.Parallel()
	command, note, _ := wrapFreehandSecrets(t, "bd")
	if !strings.Contains(command, "BEADS_DOLT_PASSWORD") || note != "" {
		t.Errorf("command %q, note %q; want the bd secret handed over", command, note)
	}
	if out, err := exec.Command("/bin/sh", "-c", command).CombinedOutput(); err != nil {
		t.Errorf("run: %v: %s", err, out)
	}
}
