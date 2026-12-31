package session

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
)

// The account override gives a FRESH spawn the env of the account it names,
// over the role's own (I-1104 FO5, design sections 2 and 5.1). The launch plan
// is built once per spawn and cannot reach a seat that is already running, and
// nothing here starts a spawn.

func overrideManager(t *testing.T) *Manager {
	t.Helper()
	mgr := &Manager{
		store:         api.NewStore(),
		adapters:      runtime.NewRegistry(),
		ProjectionDir: t.TempDir(),
		Events:        events.NewRing(16),
	}
	m, err := api.ParseManifestBytes([]byte(globalRoleBusManifest))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatalf("apply: %v", err)
	}
	for _, a := range []api.Account{
		{Name: "acct-a", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/a"}},
		{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/b"}},
	} {
		a := a
		if err := mgr.store.PutAccount(&a); err != nil {
			t.Fatal(err)
		}
	}
	return mgr
}

func putOverride(t *testing.T, mgr *Manager, roles ...string) {
	t.Helper()
	if err := mgr.store.PutFailoverOverride(&api.FailoverOverride{
		Workspace: "acme", Policy: "squad-off-a", Team: "squad", Roles: roles,
		From: "acct-a", To: "acct-b", SetAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAFreshSpawnOfARoleUnderAnOverrideGetsTheAccountEnv(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	putOverride(t, mgr, "worker")
	if got := mgr.planLaunch(sessionFor("worker", "claude")).env["CLAUDE_CONFIG_DIR"]; got != "/logins/b" {
		t.Errorf("worker CLAUDE_CONFIG_DIR = %q, want /logins/b", got)
	}
}

func TestARoleOutsideTheOverrideScopeKeepsItsOwnEnv(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	putOverride(t, mgr, "worker")
	if got, ok := mgr.planLaunch(sessionFor("research-supervisor", "claude")).env["CLAUDE_CONFIG_DIR"]; ok && got == "/logins/b" {
		t.Errorf("research-supervisor is outside the override roles and got CLAUDE_CONFIG_DIR = %q", got)
	}
}

func TestTheAccountEnvIsAppliedOverTheRolesOwn(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	putOverride(t, mgr) // the whole team
	sess := sessionFor("worker", "claude")
	sess.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/role/own", "KEEP": "yes"}
	env := mgr.planLaunch(sess).env
	if env["CLAUDE_CONFIG_DIR"] != "/logins/b" {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want the account's /logins/b over the role's own", env["CLAUDE_CONFIG_DIR"])
	}
	if env["KEEP"] != "yes" {
		t.Errorf("KEEP = %q: the account env must leave the role's other variables alone", env["KEEP"])
	}
}

func TestAClearedOverrideGivesTheNextSpawnItsOwnEnvBack(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	putOverride(t, mgr)
	sess := func() *api.Session {
		s := sessionFor("worker", "claude")
		s.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/role/own"}
		return s
	}
	if got := mgr.planLaunch(sess()).env["CLAUDE_CONFIG_DIR"]; got != "/logins/b" {
		t.Fatalf("under the override: %q, want /logins/b", got)
	}
	if _, err := mgr.store.ClearFailoverOverride("acme", "squad-off-a"); err != nil {
		t.Fatal(err)
	}
	if got := mgr.planLaunch(sess()).env["CLAUDE_CONFIG_DIR"]; got != "/role/own" {
		t.Errorf("after clear: %q, want the role's own /role/own", got)
	}
}

func TestAWorkerWithNoOverrideIsUnchanged(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	sess := sessionFor("worker", "claude")
	sess.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/role/own"}
	if got := mgr.planLaunch(sess).env["CLAUDE_CONFIG_DIR"]; got != "/role/own" {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want /role/own", got)
	}
}

// An adapter may hand back a plan with no env at all. The account env must
// still land, in a map the override makes, and not panic on a nil one.
func TestAnOverrideOntoAPlanWithNoEnvMakesTheMap(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	putOverride(t, mgr, "worker")
	plan := launchPlan{}
	s := sessionFor("worker", "claude")
	mgr.applyAccountOverride(s, &plan, mgr.store.AccountEnvForSeat(s.Workspace, s.Team, s.Role))
	if plan.env["CLAUDE_CONFIG_DIR"] != "/logins/b" {
		t.Errorf("env = %v, want CLAUDE_CONFIG_DIR=/logins/b in a map made for the plan", plan.env)
	}
}
