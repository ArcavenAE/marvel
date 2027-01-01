package session

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// An apply while a seat is still launching, stored Pending with no recorded
// file, leaves the file that launch wrote.
func TestReprojectLeavesASeatStillLaunching(t *testing.T) {
	t.Parallel()
	mgr := backendManager(t)
	sess := launchedBackendSeat(t, mgr)
	pending := *sess
	pending.State, pending.BackendOverlayPath = api.SessionPending, ""
	if err := mgr.store.CreateSession(&pending); err != nil {
		t.Fatalf("store session: %v", err)
	}
	mgr.Reproject()
	if got := passedFileEnv(t, sess)["CLAUDE_CODE_USE_BEDROCK"]; got != "1" {
		t.Errorf("selector after the apply = %v, want 1", got)
	}
}

// A command that is shell text, or a bare -- before the appended flags, takes
// --settings away from claude.
func TestBackendBehindShellTextIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		command string
		args    []string
		refused bool
	}{
		"pipe":            {"claude | tee run.log", nil, true},
		"sequence":        {"claude; exec bash", nil, true},
		"comment":         {"claude # note", nil, true},
		"and":             {"claude && true", nil, true},
		"redirect":        {"claude > out.log", nil, true},
		"bare dashes":     {"claude", []string{"--"}, true},
		"line break":      {"claude\ntrue", nil, true},
		"background":      {"claude &", nil, true},
		"command dashes":  {"claude --", nil, true},
		"launcher dashes": {"mise exec -- claude", nil, false},
		"after launcher":  {"mise exec -- claude --", nil, true},
		"launcher args":   {"mise exec -- claude", []string{"--"}, true},
		"end backslash":   {"claude \\", nil, true},
		"home path":       {"$HOME/bin/claude", nil, false},
		"quoted bar":      {"claude --append-system-prompt 'a | b; c # d'", nil, false},
		"substitution":    {"$(which claude | head -1)", nil, false},
		"hash in a word":  {"claude --name a#b", nil, false},
		"bar in argument": {"claude", []string{"a | b"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := backendManager(t)
			sess := sessionFor("worker", "claude")
			sess.Runtime.Backend = "bedrock"
			sess.Runtime.Command, sess.Runtime.Args = tc.command, tc.args
			plan := mgr.planLaunch(sess)
			_, err := mgr.applyBackendOverlay(sess, &plan)
			switch {
			case tc.refused && (err == nil || !strings.Contains(err.Error(), "--settings")):
				t.Errorf("err = %v, want a refusal that names --settings", err)
			case !tc.refused && err != nil:
				t.Errorf("refused: %v", err)
			}
		})
	}
}

// eval runs its quoted words as shell text, without the appended --settings.
func TestBackendBehindEvalIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		command string
		args    []string
		refused bool
	}{
		"quoted text":     {`eval "claude; exec bash"`, nil, true},
		"in the args":     {"env", []string{"eval", "claude"}, true},
		"word holds eval": {"/opt/eval-tools/claude", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := backendManager(t)
			sess := sessionFor("worker", "claude")
			sess.Runtime.Backend = "bedrock"
			sess.Runtime.Command, sess.Runtime.Args = tc.command, tc.args
			plan := mgr.planLaunch(sess)
			_, err := mgr.applyBackendOverlay(sess, &plan)
			switch {
			case tc.refused && (err == nil || !strings.Contains(err.Error(), "eval") || !strings.Contains(err.Error(), "--settings")):
				t.Errorf("err = %v, want a refusal that names eval and --settings", err)
			case !tc.refused && err != nil:
				t.Errorf("refused: %v", err)
			}
		})
	}
}

// A seat recorded with the overlay file may have read the variable that names
// it, so verify says what it cannot show.
func TestVerifySaysWhatItCannotShowForAnOlderSeat(t *testing.T) {
	m := &Manager{BackendOverlayDir: t.TempDir(), ProjectionDir: t.TempDir()}
	sess := newBackendTestSession("bedrock", nil)
	if _, err := m.applyBackendOverlay(sess, &launchPlan{env: map[string]string{}}); err != nil {
		t.Fatalf("overlay: %v", err)
	}
	sess.BackendIntended, sess.BackendResolved = api.BackendBedrock, api.BackendBedrock
	got := strings.Join(m.VerifyBackend(*sess).Problems, "; ")
	for _, want := range []string{"cannot be shown", "started before marvel passed the backend this way", "restart the seat to be sure"} {
		if !strings.Contains(got, want) {
			t.Errorf("problems %q lack %q", got, want)
		}
	}
}

// A passed file cut off part way is not ok.
func TestVerifyReportsACutOffPassedFile(t *testing.T) {
	t.Parallel()
	mgr := backendManager(t)
	sess := launchedBackendSeat(t, mgr)
	sess.BackendIntended, sess.BackendResolved = api.BackendBedrock, api.BackendBedrock
	if err := os.WriteFile(sess.BackendOverlayPath, []byte(`{"env":{"CLAUDE_CODE_USE_BEDROCK":`), 0o600); err != nil {
		t.Fatalf("cut the file: %v", err)
	}
	if v := mgr.VerifyBackend(*sess); v.OK || !strings.Contains(strings.Join(v.Problems, "; "), "cannot read") {
		t.Errorf("verify = %+v, want not ok and the file named unreadable", v)
	}
}

// A policy env that is present and null is not an object either.
func TestBackendRefusesANullPolicyEnv(t *testing.T) {
	t.Parallel()
	mgr := backendPolicy(t, nil)
	sess := sessionFor("worker", "claude")
	sess.Runtime.Backend = "bedrock"
	plan := mgr.planLaunch(sess)
	if plan.hold == nil || !strings.Contains(plan.hold.Error(), "env") {
		t.Errorf("hold = %v, want the launch held for the policy's env", plan.hold)
	}
}

// A settings file that reads as null is an error at the merge, not a panic.
func TestMergeIntoANullSettingsFileIsAnError(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "s.settings.json")
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	var err error
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		err = layOverFile(path, map[string]any{"env": map[string]string{"A": "1"}})
	}()
	if panicked != nil || err == nil {
		t.Errorf("err = %v, panic = %v, want an error", err, panicked)
	}
}

// A re-projection takes the launch's overlay only when its env values are
// strings, and otherwise leaves the passed file as it is.
func TestReprojectRefusesAnOverlayValueThatIsNotAString(t *testing.T) {
	t.Parallel()
	mgr := backendManager(t)
	sess := launchedBackendSeat(t, mgr)
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatalf("store session: %v", err)
	}
	before, err := os.ReadFile(sess.BackendOverlayPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	overlay := mgr.backendOverlayPath(sess.Key())
	if err := os.WriteFile(overlay, []byte(`{"env":{"CLAUDE_CODE_USE_BEDROCK":1}}`), 0o600); err != nil {
		t.Fatalf("damage the overlay: %v", err)
	}
	mgr.Reproject()
	after, err := os.ReadFile(sess.BackendOverlayPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("the passed file changed:\n%s", after)
	}
}

// A lost overlay is reported once, not on every pass.
func TestALostOverlayIsReportedOnce(t *testing.T) {
	t.Parallel()
	mgr := backendManager(t)
	ring := events.NewRing(16)
	mgr.Events = ring
	sess := launchedBackendSeat(t, mgr)
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatalf("store session: %v", err)
	}
	if err := os.WriteFile(mgr.backendOverlayPath(sess.Key()), []byte("{}"), 0o600); err != nil {
		t.Fatalf("damage the overlay: %v", err)
	}
	mgr.Reproject()
	mgr.Reproject()
	if got := ring.Snapshot(events.Filter{Kind: events.KindPolicyProjectionFailed}, 0); len(got) != 1 {
		t.Errorf("events = %+v, want one", got)
	}
}

// The account a launch was planned under decides its settings file and its log
// line, whatever the override does before the file is built.
func TestTheLaunchKeepsTheAccountItWasPlannedUnder(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, mgr *Manager){
		"cleared": func(t *testing.T, mgr *Manager) {
			if _, err := mgr.store.ClearFailoverOverride("acme", "squad-off-a"); err != nil {
				t.Fatal(err)
			}
		},
		"changed": func(t *testing.T, mgr *Manager) {
			if err := mgr.store.PutAccount(&api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{
				"CLAUDE_CODE_USE_VERTEX": "1", "AWS_PROFILE": "later",
			}}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := backendManager(t)
			if err := mgr.store.PutAccount(&api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{
				"CLAUDE_CODE_USE_BEDROCK": "0", "AWS_PROFILE": "at-plan",
			}}); err != nil {
				t.Fatal(err)
			}
			putOverride(t, mgr)
			sess := sessionFor("worker", "claude")
			sess.Runtime.Backend = "bedrock"
			plan := mgr.planLaunch(sess)
			change(t, mgr)
			var buf bytes.Buffer
			log.SetOutput(&buf)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			_, err := mgr.applyBackendOverlay(sess, &plan)
			log.SetOutput(os.Stderr)
			if err != nil {
				t.Fatalf("applyBackendOverlay: %v", err)
			}
			env := passedFileEnv(t, sess)
			for _, k := range []string{"AWS_PROFILE", "CLAUDE_CODE_USE_BEDROCK"} {
				if env[k] != plan.env[k] {
					t.Errorf("file %s = %v, pane %q", k, env[k], plan.env[k])
				}
			}
			if !strings.Contains(buf.String(), "with account acct-b it resolves to default") {
				t.Errorf("log %q does not name the account and backend of the launch", buf.String())
			}
		})
	}
}

// An override put after the launch was planned is not in the pane, so neither
// the file nor the log follows it.
func TestAnOverridePutAfterThePlanChangesNothing(t *testing.T) {
	mgr := backendManager(t)
	if err := mgr.store.PutAccount(&api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{
		"CLAUDE_CODE_USE_BEDROCK": "0", "AWS_PROFILE": "later",
	}}); err != nil {
		t.Fatal(err)
	}
	sess := sessionFor("worker", "claude")
	sess.Runtime.Backend = "bedrock"
	plan := mgr.planLaunch(sess)
	putOverride(t, mgr)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	_, err := mgr.applyBackendOverlay(sess, &plan)
	log.SetOutput(os.Stderr)
	if err != nil {
		t.Fatalf("applyBackendOverlay: %v", err)
	}
	env := passedFileEnv(t, sess)
	if env["CLAUDE_CODE_USE_BEDROCK"] != "1" || env["AWS_PROFILE"] != nil || plan.env["AWS_PROFILE"] != "" {
		t.Errorf("file env = %v, pane profile %q, want the role's backend and no account value", env, plan.env["AWS_PROFILE"])
	}
	if strings.Contains(buf.String(), "declares backend") {
		t.Errorf("log %q names a move the launch did not make", buf.String())
	}
}

// Skipping a launching backend seat skips nothing else: a launching seat with
// no backend and a running seat with one both take a policy edit.
func TestAPolicyEditStillReachesTheOtherSeats(t *testing.T) {
	for name, tc := range map[string]struct {
		backend string
		state   api.SessionState
	}{
		"launching, no backend": {"", api.SessionPending},
		"running, backend":      {"bedrock", api.SessionRunning},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := backendPolicy(t, map[string]any{"KEEP": "before"})
			sess := sessionFor("worker", "claude")
			sess.Runtime.Backend = tc.backend
			plan := mgr.planLaunch(sess)
			if _, err := mgr.applyBackendOverlay(sess, &plan); err != nil {
				t.Fatalf("applyBackendOverlay: %v", err)
			}
			sess.State = tc.state
			if err := mgr.store.CreateSession(sess); err != nil {
				t.Fatalf("store session: %v", err)
			}
			if err := mgr.store.UpdatePolicy("acme/p", func(p *api.Policy) error {
				p.Settings = map[string]any{"env": map[string]any{"KEEP": "after"}}
				return nil
			}); err != nil {
				t.Fatalf("edit the policy: %v", err)
			}
			mgr.Reproject()
			env := passedFileEnv(t, sess)
			if env["KEEP"] != "after" {
				t.Errorf("env = %v, want the edited policy", env)
			}
			if tc.backend != "" && env["CLAUDE_CODE_USE_BEDROCK"] != "1" {
				t.Errorf("env = %v, want the backend kept", env)
			}
		})
	}
}
