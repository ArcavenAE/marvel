package session

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

const freehandKey = "AWS_BEARER_TOKEN_BEDROCK"

// freehandLaunch plans a headless freehand launch whose role declares the need
// "bedrock", with the cluster's secrets being src.
func freehandLaunch(t *testing.T, src SeatSecretSource, wait time.Duration) (*Manager, func(name string) launchPlan) {
	t.Helper()
	guard := filepath.Join(t.TempDir(), "guard")
	writeFile(t, guard, "#!/bin/sh\nexit 0\n", 0o755)
	store := api.NewStore()
	mgr := NewManager(store, nil)
	mgr.Events = events.NewRing(64)
	mgr.GOOS = "linux" // no sandbox-exec wrap: the launch line is what is tested
	mgr.HarnessHomeDir = t.TempDir()
	if err := os.Chmod(mgr.HarnessHomeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.SeatSecrets, mgr.SeatSecretWait = src, wait
	mgr.SeatSecretDir = t.TempDir()
	finishHandOvers(t, mgr.SeatSecretDir)
	rt := api.Runtime{
		Name: "freehand", Command: "freehand", Mode: api.RuntimeModeHeadless, Prompt: "review",
		Freehand: &api.FreehandRuntime{Guard: guard},
	}
	if err := store.CreateWorkspace(&api.Workspace{Name: "w", Placement: api.PlacementLocalhost, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTeam(&api.Team{
		Name: "squad", Workspace: "w", Generation: 1, ConvergencePosture: api.PostureConverge, CreatedAt: time.Now().UTC(),
		Roles: []api.Role{{Name: "seat", Runtime: rt, SeatSecrets: []string{"bedrock"}}},
	}); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	// The plan, then the secret hand-over, in the order a spawn applies them.
	return mgr, func(name string) launchPlan {
		sess := &api.Session{
			Name: name, Workspace: "w", Team: "squad", Role: "seat", Generation: 1, WorkDir: work, Runtime: rt,
		}
		plan := mgr.planLaunch(sess)
		mgr.wrapSeatSecrets(sess, api.Role{Name: "seat", SeatSecrets: []string{"bedrock"}}, &plan)
		return plan
	}
}

// runPane runs a planned launch as tmux would: the daemon's inherited
// environment, which holds a key of its own, with the plan's variables set over
// it, and a stand-in freehand first on PATH that writes the key it saw.
func runPane(t *testing.T, plan launchPlan) (code int, stderr, seen string, ran bool) {
	t.Helper()
	bin := t.TempDir()
	out := filepath.Join(bin, "seen")
	writeFile(t, filepath.Join(bin, "freehand"), "#!/bin/sh\nprintf '%s' \"$"+freehandKey+"\" > '"+out+"'\n", 0o755)
	cmd := exec.Command("/bin/sh", "-c", plan.command)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", freehandKey + "=inherited-marker"}
	for k, v := range plan.env {
		if k != "PATH" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var errOut strings.Builder
	cmd.Stderr = &errOut
	// A headless launch writes its stream to a pipe, which the daemon reads
	// from the start of the pane. Without a reader the redirect would block.
	if plan.stream != nil {
		go func() {
			if f, err := plan.stream.FIFO.Open(); err == nil {
				_, _ = io.Copy(io.Discard, f)
				_ = f.Close()
			}
		}()
		// Releases the reader if the command never opened the pipe.
		defer plan.stream.FIFO.Poke()
	}
	var exit *exec.ExitError
	if err := cmd.Run(); errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run launch: %v", err)
	}
	raw, rerr := os.ReadFile(out)
	return code, errOut.String(), string(raw), rerr == nil
}

func TestFreehandSeatWithoutADeliveredKeyNeverStartsTheHarness(t *testing.T) {
	held := fakeSecrets{"bedrock": {freehandKey, "delivered-marker"}}
	for name, tc := range map[string]struct {
		src   SeatSecretSource
		late  bool // run the pane after the writer has given up
		key   string
		wantB bool
	}{
		"mapped, no value held": {src: unheldSecrets{freehandKey}},
		"need not mapped":       {src: fakeSecrets{}},
		"delivery never ends":   {src: held, late: true},
		"delivered":             {src: held, key: "delivered-marker", wantB: true},
	} {
		t.Run(name, func(t *testing.T) {
			wait := 5 * time.Second
			if tc.late {
				wait = 200 * time.Millisecond
			}
			_, plan := freehandLaunch(t, tc.src, wait)
			p := plan("seat-g1-0")
			if tc.late {
				// The writer gives up a second after the wait.
				time.Sleep(wait + 2*time.Second)
			}
			code, stderr, seen, ran := runPane(t, p)
			if tc.wantB {
				if code != 0 || !ran || seen != tc.key {
					t.Errorf("exit %d, ran %v, delivered %v; want the harness to see the delivered key", code, ran, seen == tc.key)
				}
				return
			}
			if code != 78 || ran || !strings.Contains(stderr, "marvel: freehand launch refused: no-credential") {
				t.Errorf("exit %d, ran %v, stderr %q; want 78, no harness, no-credential", code, ran, stderr)
			}
		})
	}
}

// unheldSecrets maps the need to a variable and holds no value for it.
type unheldSecrets struct{ name string }

func (u unheldSecrets) SeatSecret(string) (string, []byte, bool) { return u.name, nil, false }

func (u unheldSecrets) SeatSecretName(string) (string, bool) { return u.name, true }

func TestFreehandSeatsDoNotShareAHome(t *testing.T) {
	mgr, plan := freehandLaunch(t, fakeSecrets{}, time.Second)
	a, b := plan("seat-g1-0").env["FREEHAND_HOME"], plan("seat-g1-1").env["FREEHAND_HOME"]
	if a == "" || a == b {
		t.Fatalf("homes %q and %q, want two", a, b)
	}
	base, err := filepath.EvalSymlinks(mgr.HarnessHomeDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{a, b} {
		if !strings.HasPrefix(home, base) && !strings.HasPrefix(home, mgr.HarnessHomeDir) {
			t.Errorf("home %q is not under the seat homes", home)
		}
		if _, err := os.Stat(filepath.Join(home, "config.json")); err != nil {
			t.Errorf("no seeded config.json in %q: %v", home, err)
		}
		if _, err := os.Lstat(filepath.Join(home, "auth.json")); err == nil {
			t.Errorf("auth.json in %q", home)
		}
	}
}

// A seed that fails holds the launch: the seed carries the guard.
func TestFreehandSeedFailureHoldsTheLaunch(t *testing.T) {
	mgr, plan := freehandLaunch(t, fakeSecrets{}, time.Second)
	// A directory where config.json goes, so the seed cannot write it. The
	// home is new at each launch, so its name is fixed here and the obstacle
	// is made once the base is checked.
	mgr.newHomeName = func() string { return "0123456789ab" }
	mgr.baseChecked = func(base string) {
		if err := os.MkdirAll(filepath.Join(base, "0123456789ab", "config.json"), 0o700); err != nil {
			t.Error(err)
		}
	}
	p := plan("seat-g1-0")
	if !strings.Contains(p.homeRefusal, "seeding the private FREEHAND_HOME failed") {
		t.Errorf("homeRefusal = %q, want the launch held on the FREEHAND_HOME seed", p.homeRefusal)
	}
}

// refusedPane runs a planned launch and wants the freehand refusal named.
func refusedPane(t *testing.T, plan launchPlan, reason string) {
	t.Helper()
	code, stderr, _, ran := runPane(t, plan)
	if code != 78 || ran || !strings.HasPrefix(stderr, "marvel: freehand launch refused: "+reason+"\n") {
		t.Errorf("exit %d, ran %v, stderr %q; want 78, no harness, %s", code, ran, stderr, reason)
	}
}

// An account laid over the seat by a failover override must not move the
// seat's private home.
func TestFreehandAccountEnvCannotMoveTheHome(t *testing.T) {
	mgr, plan := freehandLaunch(t, fakeSecrets{"bedrock": {freehandKey, "delivered-marker"}}, 5*time.Second)
	if err := mgr.store.PutAccount(&api.Account{Name: "other", Harness: "freehand", Env: map[string]string{"FREEHAND_HOME": "/elsewhere"}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.store.PutFailoverOverride(&api.FailoverOverride{
		Workspace: "w", Policy: "p", Team: "squad", From: "first", To: "other", SetAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	refusedPane(t, plan("seat-g1-0"), "role-env-conflict")
}

// A freehand session with no team or role to check it against is refused.
func TestFreehandSessionWithoutARoleIsRefused(t *testing.T) {
	for name, edit := range map[string]func(*api.Session){
		"no team": func(s *api.Session) { s.Team = "nope" },
		"no role": func(s *api.Session) { s.Role = "nope" },
		"by path": func(s *api.Session) {
			s.Team, s.Runtime.Name, s.Runtime.Command = "nope", "/opt/bin/freehand", "/opt/bin/freehand"
		},
		"with a flag":           namedRuntime("nope", "freehand --continue"),
		"with a trailing blank": namedRuntime("nope", "freehand "),
		"in quotes":             namedRuntime("nope", "'freehand'"),
		"a quoted path":         namedRuntime("nope", `"/opt/my dir/freehand" --continue`),
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _ := freehandLaunch(t, fakeSecrets{}, time.Second)
			sess := &api.Session{
				Name: "seat-g1-0", Workspace: "w", Team: "squad", Role: "seat", WorkDir: t.TempDir(),
				Runtime: api.Runtime{Name: "freehand", Command: "freehand", Mode: api.RuntimeModeHeadless, Prompt: "review"},
			}
			edit(sess)
			refusedPane(t, mgr.planLaunch(sess), "no-role")
		})
	}
}

// namedRuntime is a session of this team whose runtime is the command as
// marvel run gives it, with no image.
func namedRuntime(team, command string) func(*api.Session) {
	return func(s *api.Session) { s.Team, s.Runtime.Name, s.Runtime.Command = team, command, command }
}

// A command that names freehand but does not resolve to its adapter would run
// with none of the adapter's checks.
func TestFreehandByNameWithoutItsAdapterIsRefused(t *testing.T) {
	for name, command := range map[string]string{
		"by path": "/opt/bin/freehand", "with a flag": "freehand --continue", "in quotes": "'freehand'",
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _ := freehandLaunch(t, fakeSecrets{}, time.Second)
			sess := &api.Session{
				Name: "seat-g1-0", Workspace: "w", Team: "squad", Role: "seat", WorkDir: t.TempDir(),
				Runtime: api.Runtime{Mode: api.RuntimeModeHeadless, Prompt: "review"},
			}
			namedRuntime("squad", command)(sess)
			refusedPane(t, mgr.planLaunch(sess), "no-adapter")
		})
	}
}

// What an earlier launch left in a home is not in the next one's.
func TestFreehandEachLaunchStartsInANewHome(t *testing.T) {
	mgr, plan := freehandLaunch(t, fakeSecrets{}, time.Second)
	first := plan("seat-g1-0").env["FREEHAND_HOME"]
	left := []string{"AGENTS.md", "skills/x/SKILL.md", "commands/review.md", "auth.json"}
	for _, f := range left {
		p := filepath.Join(first, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, p, "earlier", 0o600)
	}
	team, err := mgr.store.GetTeam("w/squad")
	if err != nil {
		t.Fatal(err)
	}
	// The same seat again, carrying the recorded home, as a restart does.
	next := mgr.planLaunch(&api.Session{
		Name: "seat-g1-0", Workspace: "w", Team: "squad", Role: "seat", Generation: 1,
		WorkDir: t.TempDir(), Runtime: team.Roles[0].Runtime, HarnessHome: first,
	}).env["FREEHAND_HOME"]
	if next == "" || next == first {
		t.Fatalf("home of the second launch = %q, want one that is not %q", next, first)
	}
	if !homeNameRE.MatchString(filepath.Base(next)) {
		t.Errorf("home name %q is not one the home sweep knows", filepath.Base(next))
	}
	for _, f := range left {
		if _, err := os.Lstat(filepath.Join(next, filepath.FromSlash(f))); err == nil {
			t.Errorf("%s from the earlier launch is in the new home", f)
		}
		if _, err := os.Lstat(filepath.Join(first, filepath.FromSlash(f))); err != nil {
			t.Errorf("%s was removed from the earlier home: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(next, "config.json")); err != nil {
		t.Errorf("no seeded config.json in the new home: %v", err)
	}
}
