package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A role that runs a plain command, an image with no adapter of its own, starts
// under a sandbox profile with a private directory of marvel's as SESSION_DIR
// (marvel#1741).
func TestAPlainCommandUnderARoleProfileGetsAPrivateHome(t *testing.T) {
	t.Parallel()
	r := newSandboxRig(t, api.Role{}, api.PlacementLocalhost)
	sess := r.session()
	sess.HarnessHome = ""
	sess.Runtime = api.Runtime{Name: "any-name", Command: r.harness}
	plan := r.mgr.planLaunch(sess)
	if plan.sandbox == nil {
		t.Fatalf("plan = %+v", plan)
	}
	plan.command = "'/m/marvel' 'x'"
	if fail := r.mgr.wrapInSandbox(sess, &plan); fail != nil {
		t.Fatalf("refused: %s", fail.msg)
	}
	if filepath.Dir(sess.HarnessHome) != r.mgr.HarnessHomeDir {
		t.Fatalf("HarnessHome = %q, want a directory under %q", sess.HarnessHome, r.mgr.HarnessHomeDir)
	}
	fi, err := os.Lstat(sess.HarnessHome)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the home is not a private directory: %v %v", fi, err)
	}
	if want := shellQuote("SESSION_DIR=" + sess.HarnessHome); !strings.Contains(plan.command, want) {
		t.Errorf("command lacks %s: %s", want, plan.command)
	}
	if got := plan.env["MARVEL_SEAT_HOME"]; got != sess.HarnessHome {
		t.Errorf("MARVEL_SEAT_HOME = %q, want %q", got, sess.HarnessHome)
	}
}

// runPlainHeadless starts a headless plain command under the rig's profile and
// waits for it to finish. The script runs in the workdir.
func runPlainHeadless(t *testing.T, r *sandboxSpawnRig, script string) {
	t.Helper()
	writeFile(t, r.harness, "#!/bin/sh\n"+script+"\nexit 0\n", 0o755)
	sess := r.session()
	sess.HarnessHome = ""
	sess.Runtime = api.Runtime{Name: "any-name", Command: r.harness, Mode: api.RuntimeModeHeadless}
	if err := r.mgr.Create(sess); err != nil {
		t.Fatalf("Create: %v", err)
	}
	var state api.SessionState
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		r.mgr.ReapDead()
		got, err := r.store.GetSession(sess.Key())
		if err != nil {
			t.Fatalf("the session was deleted: %v", err)
		}
		if state = got.State; state == api.SessionSucceeded {
			return
		}
	}
	t.Fatalf("state = %s, want %s", state, api.SessionSucceeded)
}

// The reduced case of marvel#1741: a headless plain command under a profile
// starts and finishes. Containment is shown under the real sandbox-exec, on
// darwin.
func TestAPlainHeadlessCommandUnderAProfileStartsAndFinishes(t *testing.T) {
	r := newSandboxSpawnRig(t)
	runPlainHeadless(t, r, `echo x > "$MARVEL_SEAT_HOME/in" && echo x > home-ok`)
	if _, err := os.Stat(filepath.Join(r.work, "home-ok")); err != nil {
		t.Errorf("the private home was not written: %v", err)
	}
}
