package session

import (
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

// SESSION_DIR is the config directory the seat really writes.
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

// A non-claude seat with no home is still refused, and so is a profile that
// names the shim for a seat with no private home to keep its state in.
func TestAHarnessWithNoHomeIsStillRefused(t *testing.T) {
	t.Parallel()
	r := newSandboxRig(t, api.Role{}, api.PlacementLocalhost)
	sess := r.session()
	sess.HarnessHome = ""
	plan := r.mgr.planLaunch(sess)
	if plan.sandbox == nil {
		t.Fatalf("plan = %+v", plan)
	}
	plan.command = "'/m/marvel' 'x'"
	if fail := r.mgr.wrapInSandbox(sess, &plan); fail == nil || fail.reason != RefusalSandboxHarness {
		t.Fatalf("fail = %+v, want a %q refusal", fail, RefusalSandboxHarness)
	}
}
