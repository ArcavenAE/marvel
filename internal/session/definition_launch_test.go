package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/runtime"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

func hashOfText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

const launchRecipe = `schema = 1
adapter = "claude"
prompt = ["definition"]
args = ["--model", "opus"]

[env]
SEAT_SCOPE = "{param:scope}"
MARVEL_FIRST_PROMPT = "hello {role}"

[mcp.bus]
command = "tool:director-mcp"
args = ["serve"]
strict = true

[params.scope]
type = "string"

[params.quiet]
type = "bool"

[when.quiet]
unset = ["OTEL_RESOURCE_ATTRIBUTES"]
`

const scopeValue = "scope-value-71c"

// launchFixture is a manager whose role "builder" names a definition, a recipe
// and no runtime of its own.
func launchFixture(t *testing.T) (*Manager, *libHost, string) {
	t.Helper()
	host, defDir := newHost(t, "ratified")
	dir := filepath.Join(host.roots[0], recLib, recLibVer)
	libWrite(t, filepath.Join(dir, "company.toml"), `name = "acme-recipes"
version = "2026-11-01-b41d0e2"
kind = "recipes"
schema = 1
requires_marvel = "0.9.0"
recipe_schema = 1
requires = { definition_schema = 1 }
source = { url = "https://example.invalid/acme-recipes.git", commit = "b41d0e2" }
`)
	libWrite(t, filepath.Join(dir, "recipes", "seat.toml"), launchRecipe)
	follow(t, host.roots[0], recLib, recLibVer)
	host.accepted = append(host.accepted, accept(t, dir, recLib, recLibVer))
	host.tools = map[string]string{"director-mcp": "/opt/acme/bin/director-mcp"}
	host.spawnLog = filepath.Join(t.TempDir(), "spawn.log")
	mgr := libManager(t, host, libName)
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error {
		team.Recipes = recLib
		team.Roles[0].Recipe = "seat"
		team.Roles[0].Params = map[string]any{"scope": scopeValue, "quiet": true}
		team.Roles[0].Runtime = api.Runtime{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return mgr, host, defDir
}

func editBuilder(t *testing.T, mgr *Manager, f func(*api.Role)) {
	t.Helper()
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error { f(&team.Roles[0]); return nil }); err != nil {
		t.Fatal(err)
	}
}

func builderSession() *api.Session {
	return &api.Session{Workspace: "acme", Team: "squad", Role: "builder", Name: "squad-builder-g1-0"}
}

// launchedLine asks until the check has answered and returns the pane's line.
func launchedLine(t *testing.T, mgr *Manager) (string, map[string]string, *api.Session) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s := builderSession()
		err := mgr.Create(s)
		if err == nil {
			cmd, env := mgr.driver.(*fake.Driver).Launched(s.PaneID)
			return cmd, env, s
		}
		if !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
			t.Fatalf("the definition role did not start: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// checkEnded waits for the role's background check without asking to launch.
func checkEnded(t *testing.T, mgr *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mgr.libraryMu.Lock()
		c := mgr.libraryChecks["acme/squad/builder"]
		done := c != nil && !c.running
		mgr.libraryMu.Unlock()
		if done {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the check never ended")
}

// flagFile reads the file named after a flag on the pane's line.
func flagFile(t *testing.T, cmd, flag string) string {
	t.Helper()
	_, rest, found := strings.Cut(strings.ReplaceAll(cmd, "'", ""), flag+" ")
	if !found {
		t.Fatalf("no %s on the line: %s", flag, cmd)
	}
	path := strings.Fields(rest)[0]
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the file of %s: %v", flag, err)
	}
	return string(data)
}

func TestADefinitionRoleStartsWithTheWholeRecipe(t *testing.T) {
	logs := captureLog(t)
	mgr, host, _ := launchFixture(t)
	cmd, env, s := launchedLine(t, mgr)

	if got := flagFile(t, cmd, "--append-system-prompt-file"); got != roleText {
		t.Errorf("system prompt = %q, want the definition byte for byte", got)
	}
	if strings.Contains(cmd, "'--append-system-prompt' ") {
		t.Errorf("a second system prompt is on the line: %s", cmd)
	}
	var mcp struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(flagFile(t, cmd, "--mcp-config")), &mcp); err != nil {
		t.Fatal(err)
	}
	if got := mcp.MCPServers["bus"]; got.Command != "/opt/acme/bin/director-mcp" || len(got.Args) != 1 {
		t.Errorf("bus server = %+v", got)
	}
	for _, want := range []string{"--strict-mcp-config", "--model", "opus", "-u OTEL_RESOURCE_ATTRIBUTES", "claude"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the line does not hold %q: %s", want, cmd)
		}
	}
	if env["SEAT_SCOPE"] != scopeValue || env["MARVEL_FIRST_PROMPT"] != "hello builder" {
		t.Errorf("recipe environment = %q and %q", env["SEAT_SCOPE"], env["MARVEL_FIRST_PROMPT"])
	}

	stored, err := mgr.store.GetSession(s.Key())
	if err != nil {
		t.Fatal(err)
	}
	lib := stored.Library
	if lib == nil || lib.Company != libName+"@"+libVer || lib.CompanyHash != host.accepted[0].Hash ||
		lib.Recipes != recLib+"@"+recLibVer || lib.RecipesHash != host.accepted[1].Hash {
		t.Errorf("library record = %+v", lib)
	}

	line, err := os.ReadFile(host.spawnLog)
	if err != nil {
		t.Fatalf("spawn log: %v", err)
	}
	f := strings.Fields(string(line))
	want := []string{
		"seat=squad-builder-g1-0", "", "role/builder@1.0.0", "status=ratified", "identity=none",
		"tree=ecc28ac", "slice=sha256:" + zeroHash, "border=sha256:" + zeroHash,
		"prompt=sha256:" + hashOfText(roleText),
	}
	if len(f) != len(want) {
		t.Fatalf("spawn line = %q", line)
	}
	for i, w := range want {
		if w != "" && f[i] != w {
			t.Errorf("spawn line field %d = %q, want %q", i, f[i], w)
		}
	}

	var named int
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "MARVEL_FIRST_PROMPT") && strings.Contains(l, "OTEL_RESOURCE_ATTRIBUTES") {
			named++
		}
	}
	if named != 1 {
		t.Errorf("lines naming the settings the recipe changed = %d, want 1", named)
	}
	for _, value := range []string{scopeValue, "hello builder", strings.TrimSpace(roleText)} {
		if strings.Contains(logs.String(), value) {
			t.Errorf("a log line holds %q", value)
		}
	}
}

// What starts is what was checked, whatever the file says by then.
func TestAFileChangedAfterTheCheckIsNotStarted(t *testing.T) {
	mgr, _, defDir := launchFixture(t)
	wantRefused(t, mgr.Create(builderSession()), checking)
	checkEnded(t, mgr)
	libWrite(t, filepath.Join(defDir, "roles", "builder.md"), "Do something else.\n")
	cmd, _, _ := launchedLine(t, mgr)
	if got := flagFile(t, cmd, "--append-system-prompt-file"); got != roleText {
		t.Errorf("system prompt = %q, want the checked text", got)
	}
}

func TestAnOldPassOrARevokedOneStartsNothing(t *testing.T) {
	for name, age := range map[string]time.Duration{"old": 2 * time.Minute, "revoked at once": 0} {
		t.Run(name, func(t *testing.T) {
			mgr, host, _ := launchFixture(t)
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			mgr.Clock = func() time.Time { return now }
			wantRefused(t, mgr.Create(builderSession()), checking)
			checkEnded(t, mgr)
			host.accepted = []config.AcceptedLibrary{}
			now = now.Add(age)
			if err := mgr.Create(builderSession()); err == nil {
				t.Fatal("started on a pass that no longer holds")
			}
			if n := mgr.driver.(*fake.Driver).PaneCount(); n != 0 {
				t.Errorf("panes = %d, want none", n)
			}
		})
	}
}

// Whatever marvel cannot apply is refused, never left out.
func TestADefinitionRoleIsRefusedRatherThanStartedShort(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*api.Role)
		want string
	}{
		"own system prompt": {func(r *api.Role) { r.Runtime.Args = []string{"--append-system-prompt", "x"} }, "--append-system-prompt"},
		"own settings":      {func(r *api.Role) { r.Runtime.Args = []string{"--settings", "/x.json"} }, "--settings"},
		"own mcp config":    {func(r *api.Role) { r.Runtime.Args = []string{"--mcp-config", "/x.json"} }, "--mcp-config"},
		"wrapper command":   {func(r *api.Role) { r.Runtime.Command = "/opt/acme/bin/wrap" }, "claude"},
		"global domain":     {func(r *api.Role) { r.Runtime.Env = map[string]string{"DIRECTOR_GLOBAL_DOMAIN": "hub"} }, "DIRECTOR_GLOBAL_DOMAIN"},
		"backend":           {func(r *api.Role) { r.Runtime.Backend = "bedrock" }, "backend"},
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _, _ := launchFixture(t)
			editBuilder(t, mgr, c.edit)
			var err error
			deadline := time.Now().Add(5 * time.Second)
			for {
				team, terr := mgr.store.GetTeam("acme/squad")
				if terr != nil {
					t.Fatal(terr)
				}
				s := builderSession()
				s.Runtime = team.Roles[0].Runtime
				err = mgr.Create(s)
				if err == nil || !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want a refusal naming %s", err, c.want)
			}
			if n := mgr.driver.(*fake.Driver).PaneCount(); n != 0 {
				t.Errorf("panes = %d, want none", n)
			}
			if _, gerr := mgr.store.GetSession("acme/squad-builder-g1-0"); gerr == nil {
				t.Error("the refused session is still stored")
			}
		})
	}
}

func TestSuccessorRefusalOfALiveSeat(t *testing.T) {
	mgr, host, _ := launchFixture(t)
	_, _, s := launchedLine(t, mgr)
	accepted := host.accepted
	ask := func() error {
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := mgr.SuccessorRefusal(s)
			if err == nil || !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
				return err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err := ask(); err != nil {
		t.Fatalf("a successor that could start is refused: %v", err)
	}
	editBuilder(t, mgr, func(r *api.Role) { r.Runtime.Args = []string{"--settings=/x.json"} })
	if err := ask(); err == nil || !strings.Contains(err.Error(), "--settings") {
		t.Errorf("err = %v, want the flag refused", err)
	}
	editBuilder(t, mgr, func(r *api.Role) { r.Runtime.Args = nil })
	host.accepted = nil
	if err := ask(); err == nil || !strings.Contains(err.Error(), "accepted list") {
		t.Errorf("err = %v, want the library refusal", err)
	}
	if err := mgr.driver.KillPane(s.PaneID); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SuccessorRefusal(s); err != nil {
		t.Errorf("a seat that has ended is held back: %v", err)
	}
	host.accepted = accepted
}

// The harness keeps one of each of these, in either form and from either side.
func TestDefinitionRefusalNamesEveryOwnedFlag(t *testing.T) {
	for _, flag := range []string{
		"--settings=/x.json", "--append-system-prompt=x", "--append-system-prompt-file",
		"--system-prompt", "--mcp-config=/x.json", "--strict-mcp-config",
	} {
		own := runtime.DefinitionRefusal(&runtime.DefinitionLaunch{}, "claude", []string{flag})
		recipe := runtime.DefinitionRefusal(&runtime.DefinitionLaunch{Args: []string{flag}}, "claude", nil)
		inCommand := runtime.DefinitionRefusal(&runtime.DefinitionLaunch{}, "claude "+flag, nil)
		if own == nil || recipe == nil || inCommand == nil {
			t.Errorf("%s: role %v, recipe %v, command %v, want all refused", flag, own, recipe, inCommand)
		}
	}
}

func TestLaunchFilesAreThisUsersAndGoWithTheSession(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	_, _, s := launchedLine(t, mgr)
	dir := mgr.launchDir(s.Key())
	for _, name := range []string{"prompt.md", "mcp.json"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", name, fi.Mode().Perm())
		}
	}
	if err := mgr.Delete(s.Key()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("launch files remain after delete: %v", err)
	}
}

// A role with no definition starts with the line it always did.
func TestARoleWithNoDefinitionGetsNoneOfTheLaunch(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	s := &api.Session{
		Workspace: "acme", Team: "squad", Role: "plain", Name: "squad-plain-g1-0",
		Runtime: api.Runtime{Name: "claude", Command: "claude"},
	}
	if err := mgr.Create(s); err != nil {
		t.Fatal(err)
	}
	cmd, env := mgr.driver.(*fake.Driver).Launched(s.PaneID)
	if !strings.Contains(strings.ReplaceAll(cmd, "'", ""), "--append-system-prompt You are squad-plain-g1-0 (role: plain, team: squad, workspace: acme).") {
		t.Errorf("line = %s", cmd)
	}
	for _, not := range []string{"--append-system-prompt-file", "--mcp-config", "env -u"} {
		if strings.Contains(cmd, not) {
			t.Errorf("line holds %q: %s", not, cmd)
		}
	}
	if _, ok := env["SEAT_SCOPE"]; ok || s.Library != nil {
		t.Errorf("a plain role got recipe environment or a library record")
	}
}

func TestACheckThatEndsAfterItsRoleIsGoneLeavesNothing(t *testing.T) {
	mgr, host, _ := launchFixture(t)
	host.block = make(chan struct{})
	wantRefused(t, mgr.Create(builderSession()), checking)
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error { team.Roles = team.Roles[1:]; return nil }); err != nil {
		t.Fatal(err)
	}
	close(host.block)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mgr.libraryMu.Lock()
		n := len(mgr.libraryChecks)
		mgr.libraryMu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("checks kept = %d, want none", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
