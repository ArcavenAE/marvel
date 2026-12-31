package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A claude seat has no private harness home: HarnessHome stays empty and the
// harness keeps its state in its config directory. A role profile must still
// start it, and the write rule is stated for that directory.

func claudeSession(r *sandboxRig, env map[string]string) *api.Session {
	sess := r.session()
	sess.HarnessHome = ""
	sess.Runtime = api.Runtime{Name: "claude", Command: r.harness, Env: env}
	return sess
}

// Restart of a claude seat under a role profile: the launch is wrapped and the
// session record is kept, where the refusal block used to delete it.
func TestAClaudeSeatUnderARoleProfileStartsAndKeepsItsSession(t *testing.T) {
	r := newSandboxSpawnRig(t)
	sess := claudeSession(r.sandboxRig, nil)
	if err := r.mgr.Create(sess); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !r.waitRan(t) {
		t.Fatal("the claude seat never ran behind sandbox-exec")
	}
	if sess.HarnessHome != "" {
		t.Errorf("a claude seat was given a private home: %s", sess.HarnessHome)
	}
	if _, err := r.store.GetSession(sess.Key()); err != nil {
		t.Fatalf("the session was deleted: %v", err)
	}
	if n := len(r.refusedEvents()); n != 0 {
		t.Errorf("%d sandbox refusals for an accepted launch", n)
	}
	raw, err := os.ReadFile(r.log)
	if err != nil {
		t.Fatal(err)
	}
	want := "SESSION_DIR=" + filepath.Join(r.mgr.RealHome, ".claude")
	if !strings.Contains(string(raw), want) {
		t.Errorf("sandbox-exec arguments lack %q:\n%s", want, raw)
	}
}

// SESSION_DIR is the config directory the harness keeps its state in.
func TestSandboxSessionDirForASeatWithNoPrivateHome(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		sess api.Session
		want string
	}{
		{"private home wins", api.Session{HarnessHome: "/h/x", Runtime: api.Runtime{Name: "codex"}}, "/h/x"},
		{"claude default", api.Session{Runtime: api.Runtime{Name: "claude"}}, "/real/.claude"},
		{"claude config dir", api.Session{Runtime: api.Runtime{Name: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/acct/a/"}}}, "/acct/a"},
		{"other harness has no home to state", api.Session{Runtime: api.Runtime{Name: "codex"}}, ""},
	}
	for _, c := range cases {
		if got := sandboxSessionDir(&c.sess, "/real"); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// A non-claude seat with no home is still refused, for want of a harness home
// it can state the write rule for.
func TestAHarnessWithNoHomeIsStillRefused(t *testing.T) {
	t.Parallel()
	r := newSandboxRig(t, api.Role{}, api.PlacementLocalhost)
	// With nowhere to make a private home, none is assigned.
	r.mgr.HarnessHomeDir = ""
	sess := r.session()
	sess.HarnessHome = ""
	plan := r.mgr.planLaunch(sess)
	if plan.sandbox == nil {
		t.Fatalf("plan = %+v", plan)
	}
	plan.command = "'/m/marvel' 'x'"
	fail := r.mgr.wrapInSandbox(sess, &plan)
	if fail == nil || fail.reason != RefusalSandboxHarness {
		t.Fatalf("fail = %+v, want a %q refusal", fail, RefusalSandboxHarness)
	}
	if !strings.Contains(fail.msg, "not an absolute path") {
		t.Errorf("refusal = %q, want the harness home or directory named as not absolute", fail.msg)
	}
}

// A CLAUDE_CONFIG_DIR that is not absolute is refused: Clean leaves a relative
// path or a "~/x" relative, and the write rule cannot be stated for it.
func TestAClaudeSeatWithARelativeConfigDirIsRefused(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"rel/dir", "~/x"} {
		r := newSandboxRig(t, api.Role{}, api.PlacementLocalhost)
		sess := claudeSession(r, map[string]string{"CLAUDE_CONFIG_DIR": dir})
		plan := r.mgr.planLaunch(sess)
		if plan.sandbox == nil {
			t.Fatalf("%q: plan = %+v", dir, plan)
		}
		plan.command = "'/m/marvel' 'x'"
		fail := r.mgr.wrapInSandbox(sess, &plan)
		if fail == nil || fail.reason != RefusalSandboxHarness {
			t.Fatalf("%q: fail = %+v, want a %q refusal", dir, fail, RefusalSandboxHarness)
		}
		if !strings.Contains(fail.msg, "not an absolute path") {
			t.Errorf("%q: refusal = %q, want the not-absolute message", dir, fail.msg)
		}
	}
}

// A profile that names the shim is refused for a claude seat, which has no
// private harness home to keep the shim's state in. The seat's SESSION_DIR is
// absolute, so the refusal is the shim's own and not the not-absolute one.
func TestAProfileNamingTheShimIsRefusedForASeatWithNoPrivateHome(t *testing.T) {
	t.Parallel()
	r, shim := shimRig(t, "(version 1)\n(deny default)\n(allow process-exec (literal (param \"DIRECTOR_MCP_BIN\")))\n")
	r.mgr.LookPath = func(name string) (string, error) {
		if name == "director-mcp" {
			return shim, nil
		}
		return "", errors.New("not found")
	}
	sess := claudeSession(r, nil)
	plan := r.mgr.planLaunch(sess)
	if plan.sandbox == nil {
		t.Fatalf("plan = %+v", plan)
	}
	plan.command = "'/m/marvel' 'x'"
	fail := r.mgr.wrapInSandbox(sess, &plan)
	if fail == nil || fail.reason != RefusalSandboxHarness {
		t.Fatalf("fail = %+v, want a %q refusal", fail, RefusalSandboxHarness)
	}
	if !strings.Contains(fail.msg, "no private harness home") {
		t.Errorf("refusal = %q, want the shim's own message", fail.msg)
	}
}
