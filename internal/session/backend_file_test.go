package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// passedFileEnv reads the env block of the settings file a plan hands its
// harness.
func passedFileEnv(t *testing.T, sess *api.Session) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(sess.ProjectionPath)
	if err != nil {
		t.Fatalf("read the file passed: %v", err)
	}
	var got struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the file passed is not JSON: %v", err)
	}
	return got.Env
}

func putAccountBEnv(t *testing.T, mgr *Manager, profile string) {
	t.Helper()
	err := mgr.store.PutAccount(&api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{
		"CLAUDE_CONFIG_DIR": "/logins/b", "AWS_PROFILE": profile, "ANTHROPIC_BASE_URL": "https://account.example",
	}})
	if err != nil {
		t.Fatalf("put account: %v", err)
	}
}

// Under a failover override the file passed agrees with the pane for every key
// the account set, and a re-projection keeps the values of the launch.
func TestBackendFileAgreesWithTheAccountEnv(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	mgr.BackendOverlayDir = filepath.Join(t.TempDir(), "backend")
	putAccountBEnv(t, mgr, "account-b")
	putOverride(t, mgr)
	sess := sessionFor("worker", "claude")
	sess.Runtime.Backend = "bedrock"
	sess.Runtime.Env = map[string]string{"AWS_PROFILE": "role-own"}

	plan := mgr.planLaunch(sess)
	if _, err := mgr.applyBackendOverlay(sess, &plan); err != nil {
		t.Fatalf("applyBackendOverlay: %v", err)
	}
	check := func(when string) {
		t.Helper()
		env := passedFileEnv(t, sess)
		for _, k := range []string{"AWS_PROFILE", "ANTHROPIC_BASE_URL", "CLAUDE_CONFIG_DIR"} {
			if env[k] != plan.env[k] {
				t.Errorf("%s: file %s = %v, pane has %q", when, k, env[k], plan.env[k])
			}
		}
		if env["CLAUDE_CODE_USE_BEDROCK"] != "1" {
			t.Errorf("%s: the file lost the backend: %v", when, env)
		}
	}
	if plan.env["AWS_PROFILE"] != "account-b" {
		t.Fatalf("pane AWS_PROFILE = %q, want the account's", plan.env["AWS_PROFILE"])
	}
	check("at launch")

	sess.State = api.SessionRunning
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatalf("store the session: %v", err)
	}
	putAccountBEnv(t, mgr, "account-later")
	mgr.Reproject()
	check("after a re-projection")
}

// A container seat cannot read the file, so a backend there is refused before
// anything is written.
func TestBackendWithAContainerPlacementIsRefused(t *testing.T) {
	r := newContainerRig(t, "test-ctr-backend", api.PlacementContainer,
		api.Role{Name: "seat", Replicas: 1, ContainerImage: "registry.example/pi:1"})
	overlays, projections := t.TempDir(), t.TempDir()
	r.mgr.BackendOverlayDir, r.mgr.ProjectionDir = overlays, projections
	sess := r.session("claude")
	sess.Runtime.Backend = "bedrock"

	err := r.mgr.Create(sess)
	if err == nil || !strings.Contains(err.Error(), "backend") || !strings.Contains(err.Error(), "container") {
		t.Fatalf("Create = %v, want a refusal that names the backend and the container", err)
	}
	if !r.neverRan(t) {
		t.Error("the seat ran")
	}
	for _, dir := range []string{overlays, projections} {
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%d file(s) written in %s", len(left), dir)
		}
	}
}

func backendPolicy(t *testing.T, env any) *Manager {
	t.Helper()
	mgr := overrideManager(t)
	mgr.BackendOverlayDir = filepath.Join(t.TempDir(), "backend")
	if err := mgr.store.CreatePolicy(&api.Policy{Name: "p", Workspace: "acme", Settings: map[string]any{"env": env}}); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := mgr.store.UpdateTeam("acme/squad", func(tm *api.Team) error {
		for i := range tm.Roles {
			if tm.Roles[i].Name == "worker" {
				tm.Roles[i].Policy = "p"
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("set the role's policy: %v", err)
	}
	return mgr
}

// The backend wins where a policy's env sets the same key, and the policy's
// other keys stay.
func TestBackendWinsOverAPolicyEnv(t *testing.T) {
	t.Parallel()
	mgr := backendPolicy(t, map[string]any{"CLAUDE_CODE_USE_BEDROCK": "0", "KEEP": "yes"})
	sess := sessionFor("worker", "claude")
	sess.Runtime.Backend = "bedrock"
	plan := mgr.planLaunch(sess)
	if _, err := mgr.applyBackendOverlay(sess, &plan); err != nil {
		t.Fatalf("applyBackendOverlay: %v", err)
	}
	env := passedFileEnv(t, sess)
	if env["CLAUDE_CODE_USE_BEDROCK"] != "1" || env["KEEP"] != "yes" {
		t.Errorf("env = %v, want the backend's selector and the policy's KEEP", env)
	}
}

// A policy env that is not an object cannot be merged, and is not replaced
// without a word.
func TestBackendRefusesAPolicyEnvThatIsNotAnObject(t *testing.T) {
	t.Parallel()
	mgr := backendPolicy(t, "nope")
	sess := sessionFor("worker", "claude")
	sess.Runtime.Backend = "bedrock"
	plan := mgr.planLaunch(sess)
	if plan.hold == nil || !strings.Contains(plan.hold.Error(), "env") {
		t.Errorf("hold = %v, command %q, want the launch held for the policy's env", plan.hold, plan.command)
	}
}

// Only the flag itself counts as the role's own --settings, not text that
// mentions it.
func TestBackendAllowsAPromptThatMentionsSettings(t *testing.T) {
	t.Parallel()
	mgr := overrideManager(t)
	mgr.BackendOverlayDir = filepath.Join(t.TempDir(), "backend")
	sess := sessionFor("worker", "claude")
	sess.Runtime.Backend = "bedrock"
	sess.Runtime.Args = []string{"--append-system-prompt", "never pass --settings yourself"}
	plan := mgr.planLaunch(sess)
	if _, err := mgr.applyBackendOverlay(sess, &plan); err != nil {
		t.Errorf("applyBackendOverlay: %v", err)
	}
}
