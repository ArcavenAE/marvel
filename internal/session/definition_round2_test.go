package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime"
)

// countingRoots counts the library checks that began.
type countingRoots struct {
	*libHost
	roots atomic.Int32
}

func (h *countingRoots) Roots() ([]string, error) {
	h.roots.Add(1)
	return h.libHost.Roots()
}

func countChecks(mgr *Manager, host *libHost) *countingRoots {
	c := &countingRoots{libHost: host}
	mgr.Libraries = c
	return c
}

// roleSession is builderSession with the role's runtime, as the controller
// makes a seat.
func roleSession(t *testing.T, mgr *Manager) *api.Session {
	t.Helper()
	team, err := mgr.store.GetTeam("acme/squad")
	if err != nil {
		t.Fatal(err)
	}
	sess := builderSession()
	sess.Runtime = team.Roles[0].Runtime
	return sess
}

// secondAsk runs one check, one start that fails, and a second start, and
// returns both answers and how many reads the second one began.
func secondAsk(t *testing.T, mgr *Manager, checks *countingRoots) (more int32, first, second error) {
	t.Helper()
	wantRefused(t, mgr.Create(roleSession(t, mgr)), checking)
	checkEnded(t, mgr)
	first = mgr.Create(roleSession(t, mgr))
	read := checks.roots.Load()
	second = mgr.Create(roleSession(t, mgr))
	checkEnded(t, mgr)
	return checks.roots.Load() - read, first, second
}

func TestARefusalFromTheAdapterStandsForTheSameInputs(t *testing.T) {
	mgr, host, _ := launchFixture(t)
	editBuilder(t, mgr, func(r *api.Role) { r.Runtime.Args = []string{"--settings=/x.json"} })
	more, first, second := secondAsk(t, mgr, countChecks(mgr, host))
	wantRefused(t, first, "--settings")
	wantRefused(t, second, "--settings")
	if more != 0 {
		t.Errorf("the second ask began %d more library reads, want none", more)
	}
}

type noPane struct{ TmuxDriver }

func (noPane) NewPaneAt(string, string, string, string, map[string]string, bool) (string, error) {
	return "", errors.New("tmux refused the pane")
}

func TestATmuxFailureStandsForTheSameInputs(t *testing.T) {
	mgr, host, _ := launchFixture(t)
	mgr.driver = noPane{mgr.driver}
	more, first, second := secondAsk(t, mgr, countChecks(mgr, host))
	if first == nil || !strings.Contains(first.Error(), "tmux refused the pane") {
		t.Fatalf("control: first = %v, want the tmux failure", first)
	}
	wantRefused(t, second, "tmux refused the pane")
	if more != 0 {
		t.Errorf("the second ask began %d more library reads, want none", more)
	}
}

// clocked puts the manager on a clock the test moves.
func clocked(mgr *Manager) func(time.Duration) {
	var mu sync.Mutex
	now := time.Now().UTC()
	mgr.Clock = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	return func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
}

func TestAPassThatAgesAtTheGateIsNotStarted(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	advance := clocked(mgr)
	mgr.SpawnGate = func() string { advance(31 * time.Second); return "" }
	wantRefused(t, mgr.Create(builderSession()), checking)
	checkEnded(t, mgr)
	wantRefused(t, mgr.Create(builderSession()), "too old")
	if rows := mgr.store.ListSessions(); len(rows) != 0 {
		t.Errorf("sessions = %d, want none", len(rows))
	}
}

func TestAPassIsUsedForThirtySeconds(t *testing.T) {
	for _, c := range []struct {
		age   time.Duration
		start bool
	}{{20 * time.Second, true}, {31 * time.Second, false}} {
		mgr, _, _ := launchFixture(t)
		advance := clocked(mgr)
		wantRefused(t, mgr.Create(builderSession()), checking)
		checkEnded(t, mgr)
		advance(c.age)
		err := mgr.Create(builderSession())
		if started := err == nil; started != c.start {
			t.Errorf("a pass %s old: started %v (%v), want %v", c.age, started, err, c.start)
		}
		checkEnded(t, mgr)
	}
}

func TestOnePassAskedForTwiceAtOnceStartsOneSeat(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	wantRefused(t, mgr.Create(builderSession()), checking)
	checkEnded(t, mgr)
	var started atomic.Int32
	var wg sync.WaitGroup
	for _, name := range []string{"squad-builder-g1-0", "squad-builder-g1-1"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := builderSession()
			s.Name = name
			if mgr.Create(s) == nil {
				started.Add(1)
			}
		}()
	}
	wg.Wait()
	checkEnded(t, mgr)
	if n := started.Load(); n != 1 {
		t.Errorf("seats started = %d, want one", n)
	}
}

// startedOnce asks until the check has answered and returns the answer.
func startedOnce(t *testing.T, mgr *Manager) error {
	t.Helper()
	wantRefused(t, mgr.Create(roleSession(t, mgr)), checking)
	checkEnded(t, mgr)
	return mgr.Create(roleSession(t, mgr))
}

func TestNoPromptFileStaysWhenTheServerFileCannotBeWritten(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	dir := mgr.launchDir("acme/squad-builder-g1-0")
	// A folder where mcp.json goes, so the second write fails.
	if err := os.MkdirAll(filepath.Join(dir, "mcp.json", "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, startedOnce(t, mgr), "launch file")
	if _, err := os.Stat(filepath.Join(dir, "prompt.md")); !os.IsNotExist(err) {
		t.Errorf("prompt.md stays after a launch that did not happen: %v", err)
	}
}

func TestABareDashDashIsRefused(t *testing.T) {
	own := runtime.DefinitionRefusal(&runtime.DefinitionLaunch{}, "claude", []string{"--"})
	recipe := runtime.DefinitionRefusal(&runtime.DefinitionLaunch{Args: []string{"--"}}, "claude", nil)
	inCommand := runtime.DefinitionRefusal(&runtime.DefinitionLaunch{}, "claude --", nil)
	if own == nil || recipe == nil || inCommand == nil {
		t.Errorf("role %v, recipe %v, command %v, want all refused", own, recipe, inCommand)
	}
}

func TestARecipeThatResumesGetsNoSessionID(t *testing.T) {
	ctx := &runtime.LaunchContext{
		Session:    &api.Session{Runtime: api.Runtime{Command: "claude"}},
		Definition: &runtime.DefinitionLaunch{Args: []string{"--continue"}},
	}
	if (&runtime.Claude{}).AssignsSessionID(ctx) {
		t.Error("marvel would name a session the recipe asks to continue")
	}
}

// refusedWithNoTrace wants the start refused, with no seat and no spawn line.
func refusedWithNoTrace(t *testing.T, mgr *Manager, spawnLog string, parts ...string) {
	t.Helper()
	wantRefused(t, startedOnce(t, mgr), parts...)
	if rows := mgr.store.ListSessions(); len(rows) != 0 {
		t.Errorf("sessions = %d, want none", len(rows))
	}
	if data, err := os.ReadFile(spawnLog); err == nil && len(data) > 0 {
		t.Errorf("a spawn line was written for a refused launch: %s", data)
	}
}

func TestAScheduledRunThatSkipsChecksIsRefused(t *testing.T) {
	mgr, host, _ := launchFixture(t)
	editBuilder(t, mgr, func(r *api.Role) {
		r.Schedule = &api.SchedulePolicy{Cron: "0 6 * * *", Timezone: "Etc/UTC"}
		r.Runtime.Args = []string{"--dangerously-skip-permissions"}
	})
	refusedWithNoTrace(t, mgr, host.spawnLog, "permission checks")
}

func TestASpawnLogThatIsNoRegularFileIsRefused(t *testing.T) {
	mgr, host, _ := launchFixture(t)
	host.spawnLog = os.DevNull
	wantRefused(t, startedOnce(t, mgr), "regular file")
}

// rerecipe replaces the recipe's text and accepts the new tree.
func rerecipe(t *testing.T, host *libHost, body string) {
	t.Helper()
	dir := filepath.Join(host.roots[0], recLib, recLibVer)
	libWrite(t, filepath.Join(dir, "recipes", "seat.toml"), body)
	host.accepted[1] = accept(t, dir, recLib, recLibVer)
}

func recipeWith(t *testing.T, old, now string) string {
	t.Helper()
	body := strings.Replace(launchRecipe, old, now, 1)
	if body == launchRecipe {
		t.Fatalf("the recipe does not hold %q", old)
	}
	return body
}

func TestARecipeCannotSetTheGlobalDomainForARoleWithoutTheTier(t *testing.T) {
	mgr, host, _ := launchFixture(t)
	rerecipe(t, host, recipeWith(t, "[env]\n", "[env]\nDIRECTOR_GLOBAL_DOMAIN = \"elsewhere\"\n"))
	refusedWithNoTrace(t, mgr, host.spawnLog, "DIRECTOR_GLOBAL_DOMAIN")
}

func overrideAccount(t *testing.T, mgr *Manager) {
	t.Helper()
	if err := mgr.store.PutAccount(&api.Account{Name: "b", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/b"}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.store.PutFailoverOverride(&api.FailoverOverride{
		Workspace: "acme", Policy: "p", Team: "squad", From: "a", To: "b", SetAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnAccountsValueWinsOverTheRecipe(t *testing.T) {
	for name, recipe := range map[string][2]string{
		"set":   {"[env]\n", "[env]\nCLAUDE_CONFIG_DIR = \"/recipe/home\"\n"},
		"unset": {`unset = ["OTEL_RESOURCE_ATTRIBUTES"]`, `unset = ["OTEL_RESOURCE_ATTRIBUTES", "CLAUDE_CONFIG_DIR"]`},
	} {
		t.Run(name, func(t *testing.T) {
			mgr, host, _ := launchFixture(t)
			rerecipe(t, host, recipeWith(t, recipe[0], recipe[1]))
			overrideAccount(t, mgr)
			cmd, env, s := launchedLine(t, mgr)
			if env["CLAUDE_CONFIG_DIR"] != "/logins/b" {
				t.Errorf("pane CLAUDE_CONFIG_DIR = %q, want the account's", env["CLAUDE_CONFIG_DIR"])
			}
			if strings.Contains(cmd, "-u CLAUDE_CONFIG_DIR") {
				t.Errorf("the line removes the account's value: %s", cmd)
			}
			if s.HomePath != "/logins/b" {
				t.Errorf("recorded home = %q, want the account's", s.HomePath)
			}
		})
	}
}

func TestTheClusterAndRoleNamesARecipeChangesAreLogged(t *testing.T) {
	logs := captureLog(t)
	mgr, host, _ := launchFixture(t)
	body := recipeWith(t, "[env]\n", "[env]\nDIRECTOR_CLUSTER = \"c1\"\n")
	body = strings.Replace(body, `unset = ["OTEL_RESOURCE_ATTRIBUTES"]`, `unset = ["DIRECTOR_GLOBAL_ROLE"]`, 1)
	rerecipe(t, host, body)
	launchedLine(t, mgr)
	if !strings.Contains(logs.String(), "DIRECTOR_CLUSTER, DIRECTOR_GLOBAL_ROLE") {
		t.Errorf("the log names neither: %s", logs.String())
	}
}
