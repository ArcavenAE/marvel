package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

const (
	libName   = "acme-roles"
	libVer    = "2026-11-01-ecc28ac"
	checking  = "still being checked"
	roleText  = "Build what the item says.\n"
	zeroHash  = "0000000000000000000000000000000000000000000000000000000000000000"
	recLib    = "acme-recipes"
	recLibVer = "2026-11-01-b41d0e2"
)

type libHost struct {
	roots    []string
	accepted []config.AcceptedLibrary
	block    chan struct{} // when set, Roots waits for it
	tools    map[string]string
	spawnLog string
}

func (h *libHost) Roots() ([]string, error) {
	if h.block != nil {
		<-h.block
	}
	return h.roots, nil
}

func (h *libHost) Tool(n string) (string, bool) {
	p, ok := h.tools[n]
	return p, ok
}
func (h *libHost) SpawnLog() (string, error)                   { return h.spawnLog, nil }
func (*libHost) Var(string) (string, bool)                     { return "", false }
func (*libHost) MarvelVersion() string                         { return "dev" }
func (h *libHost) Accepted() ([]config.AcceptedLibrary, error) { return h.accepted, nil }

func libWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// follow points a library's current link at one version, for a pin by name.
func follow(t *testing.T, root, name, version string) {
	t.Helper()
	if err := os.Symlink(version, filepath.Join(root, name, "current")); err != nil {
		t.Fatal(err)
	}
}

// accept returns the accepted-list entry for a version directory as it is now.
func accept(t *testing.T, dir, name, version string) config.AcceptedLibrary {
	t.Helper()
	hash, err := company.TreeHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	return config.AcceptedLibrary{Name: name, Version: version, Hash: hash}
}

// newHost writes a definitions library with one role of the given status and
// lists it.
func newHost(t *testing.T, status string) (*libHost, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, libName, libVer)
	sum := sha256.Sum256([]byte(roleText))
	libWrite(t, filepath.Join(dir, "roles", "builder.md"), roleText)
	libWrite(t, filepath.Join(dir, "company.toml"), fmt.Sprintf(`name = %q
version = %q
kind = "definitions"
schema = 1
requires_marvel = "0.9.0"
definition_schema = 1
source = { url = "https://example.invalid/acme-roles.git", contents_tree = "0123456789012345678901234567890123456789", commit = "ecc28ac" }

[[definitions]]
id = "role/builder"
version = "1.0.0"
status = %q
sha256 = %q
slice = "sha256:%s"
border = "sha256:%s"
`, libName, libVer, status, hex.EncodeToString(sum[:]), zeroHash, zeroHash))
	follow(t, root, libName, libVer)
	return &libHost{roots: []string{root}, accepted: []config.AcceptedLibrary{accept(t, dir, libName, libVer)}}, dir
}

// libManager applies a team with a role "builder" that names a definition and a
// role "plain" that does not, and returns a manager reading host.
func libManager(t *testing.T, host *libHost, pin string) *Manager {
	t.Helper()
	return libManagerOn(t, api.NewStore(), host, pin)
}

func libManagerOn(t *testing.T, store *api.Store, host *libHost, pin string) *Manager {
	t.Helper()
	mgr := NewManager(store, fake.New())
	mgr.ProjectionDir = t.TempDir()
	mgr.Events = events.NewRing(32)
	mgr.Libraries = host
	mgr.adapters.Register(&placementSpy{})
	doc := `
[workspace]
name = "acme"

[[team]]
name = "squad"

  [[team.role]]
  name = "builder"
  replicas = 1
    [team.role.runtime]
    image = "claude"
    command = "claude"

  [[team.role]]
  name = "plain"
  replicas = 1
    [team.role.runtime]
    image = "placementspy"
    command = "placementspy"
`
	m, err := api.ParseManifestBytes([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatal(err)
	}
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error {
		team.Company = pin
		team.Roles[0].Definition = "role/builder"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return mgr
}

func start(mgr *Manager, role string) error {
	run := api.Runtime{Name: "placementspy", Command: "placementspy"}
	// A role that names a definition starts claude, the one adapter applied.
	if team, err := mgr.store.GetTeam("acme/squad"); err == nil && role == "builder" && len(team.Roles) > 0 && team.Roles[0].Definition != "" {
		run = api.Runtime{Name: "claude", Command: "claude"}
	}
	return mgr.Create(&api.Session{
		Workspace: "acme", Team: "squad", Role: role, Name: "squad-" + role + "-g1-0",
		Runtime: run,
	})
}

// settled starts the role until the background check has a verdict.
func settled(t *testing.T, mgr *Manager) error {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := start(mgr, "builder")
		if err == nil || !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func mustStart(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("the role was not started: %v", err)
	}
}

func wantRefused(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the role with a definition was started; want a refusal holding %q", parts)
	}
	if !errors.Is(err, ErrPlacementRefused) {
		t.Fatalf("not a placement refusal: %v", err)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Fatalf("refusal %q does not hold %q", err, p)
		}
	}
}

// A role whose libraries pass every check is started.
func TestDefinitionRoleThatPassesIsStarted(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mustStart(t, settled(t, libManager(t, host, libName)))
}

// A library that is not on the accepted list is refused, naming the library,
// its version and the hash it has now.
func TestUnlistedLibraryIsRefused(t *testing.T) {
	cases := map[string]func(t *testing.T, h *libHost, dir string){
		"no list":       func(_ *testing.T, h *libHost, _ string) { h.accepted = nil },
		"other hash":    func(_ *testing.T, h *libHost, _ string) { h.accepted[0].Hash = zeroHash },
		"other version": func(_ *testing.T, h *libHost, _ string) { h.accepted[0].Version = "2026-01-01-0000000" },
		"other name":    func(_ *testing.T, h *libHost, _ string) { h.accepted[0].Name = "other" },
		"tree changed": func(t *testing.T, _ *libHost, dir string) {
			libWrite(t, filepath.Join(dir, "extra.md"), "added after listing\n")
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			host, dir := newHost(t, "ratified")
			breakIt(t, host, dir)
			now := accept(t, dir, libName, libVer)
			wantRefused(t, settled(t, libManager(t, host, libName)), libName, libVer, now.Hash, "accepted list")
		})
	}
}

// A team that pins recipes has that library checked against the list too.
func TestUnlistedRecipesLibraryIsRefused(t *testing.T) {
	host, _ := newHost(t, "ratified")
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
	follow(t, host.roots[0], recLib, recLibVer)
	mgr := libManager(t, host, libName)
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error { team.Recipes = recLib; return nil }); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, settled(t, mgr), recLib, recLibVer, accept(t, dir, recLib, recLibVer).Hash, "accepted list")
}

// The checks internal/company makes refuse the launch with their own message.
func TestFailedLibraryCheckRefuses(t *testing.T) {
	for name, c := range map[string]struct{ status, pin, want string }{
		"pin in no root":        {"ratified", "absent-lib", "absent-lib"},
		"team names no library": {"ratified", "", "names no company"},
		"retired definition":    {"retired", libName, "retired"},
		"proposal not allowed":  {"proposal", libName, "proposal"},
	} {
		t.Run(name, func(t *testing.T) {
			host, _ := newHost(t, c.status)
			err := settled(t, libManager(t, host, c.pin))
			wantRefused(t, err, c.want)
			if err == nil {
				t.Fatalf("a failed check reads as passed: %v", err)
			}
		})
	}
}

func TestAllowProposalPassesAListedProposal(t *testing.T) {
	host, _ := newHost(t, "proposal")
	mgr := libManager(t, host, libName)
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error { team.Roles[0].AllowProposal = true; return nil }); err != nil {
		t.Fatal(err)
	}
	mustStart(t, settled(t, mgr))
}

// A broken pin stops the role that names a definition and no other.
func TestRoleWithoutDefinitionStartsWhenThePinIsBroken(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, "absent-lib")
	wantRefused(t, settled(t, mgr), "absent-lib")
	if err := start(mgr, "plain"); err != nil {
		t.Fatalf("a role with no definition did not start: %v", err)
	}
}

// The library is read off the caller, which holds the controller's lock: a host
// that does not answer delays no launch.
func TestLibraryCheckDoesNotBlockTheCaller(t *testing.T) {
	host, _ := newHost(t, "ratified")
	host.block = make(chan struct{})
	t.Cleanup(func() { close(host.block) })
	mgr := libManager(t, host, libName)
	done := make(chan error, 1)
	go func() { done <- start(mgr, "builder") }()
	select {
	case err := <-done:
		wantRefused(t, err, checking)
	case <-time.After(2 * time.Second):
		t.Fatal("the launch waited on the library check")
	}
}

// A refusal that waiting cannot mend is held: a later minute does not start the
// role, even once the cause is gone.
func TestARefusedRoleIsHeld(t *testing.T) {
	host, _ := newHost(t, "ratified")
	listed := host.accepted
	host.accepted = nil
	mgr := libManager(t, host, libName)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mgr.Clock = func() time.Time { return now }
	wantRefused(t, settled(t, mgr), "accepted list")
	host.accepted = listed
	now = now.Add(10 * time.Minute)
	wantRefused(t, settled(t, mgr), "accepted list")
}

type countingHost struct {
	*libHost
	reads atomic.Int32
}

func (h *countingHost) Accepted() ([]config.AcceptedLibrary, error) {
	h.reads.Add(1)
	<-h.block
	return h.accepted, nil
}

// A root or list that never answers holds one check for a role, however often
// the reconciler asks and however long it waits.
func TestOneCheckInFlightPerRole(t *testing.T) {
	base, _ := newHost(t, "ratified")
	base.block = make(chan struct{})
	host := &countingHost{libHost: base}
	t.Cleanup(func() { close(base.block) })
	mgr := libManager(t, base, libName)
	mgr.Libraries = host
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mgr.Clock = func() time.Time { return now }
	for i := 0; i < 20; i++ {
		wantRefused(t, start(mgr, "builder"))
		now = now.Add(time.Hour)
	}
	deadline := time.Now().Add(time.Second)
	for host.reads.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := host.reads.Load(); got != 1 {
		t.Fatalf("checks in flight = %d, want 1", got)
	}
}

// Checking is silent; a refusal is one event until its text changes.
func TestRefusalIsReportedOnceUntilItChanges(t *testing.T) {
	host, _ := newHost(t, "ratified")
	listed := host.accepted
	host.accepted = nil
	mgr := libManager(t, host, libName)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mgr.Clock = func() time.Time { return now }
	count := func() int {
		n := 0
		for _, e := range mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 100) {
			if e.Kind == events.KindSessionPlacementRefused {
				n++
			}
		}
		return n
	}
	wantRefused(t, start(mgr, "builder"), checking)
	if got := count(); got != 0 {
		t.Fatalf("events while checking = %d, want 0", got)
	}
	for i := 0; i < 30; i++ {
		wantRefused(t, settled(t, mgr), "accepted list")
		now = now.Add(2 * time.Minute)
	}
	if got := count(); got != 1 {
		t.Fatalf("events for one standing refusal over an hour = %d, want 1", got)
	}
	// The role is held: a fixed list does not start it, and says nothing new.
	host.accepted = listed
	wantRefused(t, settled(t, mgr), "accepted list")
	if got := count(); got != 1 {
		t.Fatalf("refusal events after the list was fixed = %d, want still 1", got)
	}
}

// A check that does not end must not read as a normal first step for good: past
// a minute it is a standing refusal, reported once, until the check answers.
func TestCheckThatDoesNotEndIsReported(t *testing.T) {
	host, _ := newHost(t, "ratified")
	host.block = make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(host.block) }) }
	t.Cleanup(release)
	mgr := libManager(t, host, libName)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mgr.Clock = func() time.Time { return now }
	count := func() int {
		n := 0
		for _, e := range mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 100) {
			if e.Kind == events.KindSessionPlacementRefused {
				n++
			}
		}
		return n
	}
	wantRefused(t, start(mgr, "builder"), checking)
	now = now.Add(30 * time.Second)
	wantRefused(t, start(mgr, "builder"), checking)
	for i := 0; i < 5; i++ {
		now = now.Add(time.Minute)
		wantRefused(t, start(mgr, "builder"), "has not finished after 1m")
	}
	if got := count(); got != 1 {
		t.Fatalf("events for a check that does not end = %d, want 1", got)
	}
	// The answer comes past the limit, so it does not start the role.
	release()
	wantRefused(t, verdict(t, mgr), "did not finish within 1m")
}

// A role that is removed or scaled to zero keeps no library refusal.
func TestClearingARolesRefusalDropsTheLibraryOne(t *testing.T) {
	host, _ := newHost(t, "ratified")
	host.accepted = nil
	mgr := libManager(t, host, libName)
	wantRefused(t, settled(t, mgr), "accepted list")
	if got := mgr.PlacementRefusals(); len(got) != 1 {
		t.Fatalf("setup: %d standing refusals, want 1", len(got))
	}
	mgr.ClearPlacementRefusal("acme", "squad", "builder")
	if got := mgr.PlacementRefusals(); len(got) != 0 {
		t.Errorf("refusals after the clear = %+v, want none", got)
	}
}

// Everything the verdict reads starts a new check when it changes.
func TestAChangedRoleIsCheckedAgain(t *testing.T) {
	for name, c := range map[string]struct{ before, after func(*api.Role) }{
		"environment": {func(*api.Role) {}, func(r *api.Role) { r.Runtime.Env = map[string]string{"A": "1"} }},
		"global role": {func(*api.Role) {}, func(r *api.Role) { r.GlobalRole = api.GlobalRoleSupervisor }},
		"param type": {
			func(r *api.Role) { r.Params = map[string]any{"cue": "true"} },
			func(r *api.Role) { r.Params = map[string]any{"cue": true} },
		},
	} {
		t.Run(name, func(t *testing.T) {
			host, _ := newHost(t, "ratified")
			mgr := libManager(t, host, libName)
			edit := func(f func(*api.Role)) {
				if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error { f(&team.Roles[0]); return nil }); err != nil {
					t.Fatal(err)
				}
			}
			edit(c.before)
			// Params with no recipe pass the check and are refused at the launch.
			if err := settled(t, mgr); err != nil && !strings.Contains(err.Error(), "names no recipe") {
				t.Fatalf("the role was not started: %v", err)
			}
			edit(c.after)
			wantRefused(t, start(mgr, "builder"), checking)
		})
	}
}

type panicHost struct{ *libHost }

func (panicHost) Accepted() ([]config.AcceptedLibrary, error) { panic("the list reader broke") }

// The check runs on its own goroutine, where a panic would end the daemon.
func TestAPanicInTheCheckIsARefusal(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	mgr.Libraries = panicHost{host}
	team, err := mgr.store.GetTeam("acme/squad")
	if err != nil {
		t.Fatal(err)
	}
	c := &libraryCheck{running: true}
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("a panic in the check reached its caller: %v", p)
			}
		}()
		mgr.runLibraryCheck(c, libraryRequest{team: team, role: team.Roles[0]}, "")
	}()
	if c.running || !strings.Contains(c.verdict, "library check failed") {
		t.Errorf("after a panic: running %v verdict %q, want a finished check that says it failed", c.running, c.verdict)
	}
}

// applyDuringPrepare runs an apply between the launch's first check and its
// spawn: the adapter is prepared in that window.
type applyDuringPrepare struct {
	placementSpy
	apply func()
}

func (a *applyDuringPrepare) Prepare(ctx *runtime.LaunchContext) (*runtime.LaunchResult, error) {
	a.apply()
	return a.placementSpy.Prepare(ctx)
}

// streamingSpy is applyDuringPrepare for a harness whose output marvel reads,
// so the launch makes a pipe before it can be refused.
type streamingSpy struct{ applyDuringPrepare }

func (*streamingSpy) SupportsStream(*runtime.LaunchContext) bool { return true }

func (s *streamingSpy) Prepare(ctx *runtime.LaunchContext) (*runtime.LaunchResult, error) {
	res, err := s.applyDuringPrepare.Prepare(ctx)
	if err == nil {
		res.Stream = &runtime.StreamSpec{Format: runtime.StreamFormatClaudeCodeJSON, Path: ctx.StreamPath}
	}
	return res, err
}

func TestALaunchRefusedAtTheSpawnLeavesNoPipe(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	mgr.StreamDir = filepath.Join(t.TempDir(), "streams")
	setDefinition := func(definition string) {
		if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error {
			team.Roles[0].Definition = definition
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	setDefinition("")
	made := 0
	spy := &streamingSpy{}
	spy.apply = func() {
		entries, err := os.ReadDir(mgr.StreamDir)
		if err != nil {
			t.Fatal(err)
		}
		made = len(entries)
		setDefinition("role/builder")
	}
	mgr.adapters.Register(spy)
	wantRefused(t, start(mgr, "builder"))
	if made != 1 {
		t.Fatalf("control: %d pipes during the launch, want 1", made)
	}
	left, err := os.ReadDir(mgr.StreamDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("the refused launch left %d pipes", len(left))
	}
}

// An apply during a launch must not let it start without the text its role
// names, in either order.
func TestAnApplyDuringALaunchStartsNoSessionWithoutTheText(t *testing.T) {
	edit := func(t *testing.T, mgr *Manager, f func(*api.Team)) {
		if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error { f(team); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	removeBuilder := func(team *api.Team) { team.Roles = team.Roles[1:] }
	sess := func(role, definition string) *api.Session {
		return &api.Session{
			Workspace: "acme", Team: "squad", Role: role, Name: "squad-" + role + "-g1-0", Definition: definition,
			Runtime: api.Runtime{Name: "placementspy", Command: "placementspy"},
		}
	}
	t.Run("a definition added before the spawn", func(t *testing.T) {
		host, _ := newHost(t, "ratified")
		mgr := libManager(t, host, libName)
		edit(t, mgr, func(team *api.Team) { team.Roles[0].Definition = "" })
		spy := &applyDuringPrepare{apply: func() {
			edit(t, mgr, func(team *api.Team) { team.Roles[0].Definition = "role/builder" })
		}}
		mgr.adapters.Register(spy)
		err := mgr.Create(sess("builder", ""))
		wantRefused(t, err)
		if _, got := mgr.store.GetSession("acme/squad-builder-g1-0"); got == nil {
			t.Error("the refused session is still stored")
		}
	})
	t.Run("the role removed before the check", func(t *testing.T) {
		host, _ := newHost(t, "ratified")
		mgr := libManager(t, host, libName)
		edit(t, mgr, removeBuilder)
		wantRefused(t, mgr.Create(sess("builder", "role/builder")))
	})
	t.Run("the definition removed before the check", func(t *testing.T) {
		host, _ := newHost(t, "ratified")
		mgr := libManager(t, host, libName)
		edit(t, mgr, func(team *api.Team) { team.Roles[0].Definition = "" })
		wantRefused(t, mgr.Create(sess("builder", "role/builder")))
		if err := mgr.Create(sess("builder", "")); err != nil {
			t.Fatalf("the plain role did not start on the next pass: %v", err)
		}
	})
	// No definition role passes the first check yet, so the hook gives the
	// session the definition a passing check would have left on it.
	t.Run("the definition removed before the spawn", func(t *testing.T) {
		host, _ := newHost(t, "ratified")
		mgr := libManager(t, host, libName)
		edit(t, mgr, func(team *api.Team) { team.Roles[0].Definition = "" })
		s := sess("builder", "")
		mgr.adapters.Register(&applyDuringPrepare{apply: func() { s.Definition = "role/builder" }})
		wantRefused(t, mgr.Create(s))
		if _, got := mgr.store.GetSession("acme/squad-builder-g1-0"); got == nil {
			t.Error("the refused session is still stored")
		}
	})
	t.Run("an ad-hoc run with no role", func(t *testing.T) {
		host, _ := newHost(t, "ratified")
		mgr := libManager(t, host, libName)
		if err := mgr.Create(sess("adhoc", "")); err != nil {
			t.Fatalf("an ad-hoc run did not start: %v", err)
		}
	})
}

// A scale to zero and back clears a role's refusals. A check that has not
// answered must stay the role's one check, or each cycle leaves another behind.
func TestClearingARefusalKeepsTheCheckThatIsStillRunning(t *testing.T) {
	base, _ := newHost(t, "ratified")
	base.block = make(chan struct{})
	host := &countingHost{libHost: base}
	t.Cleanup(func() { close(base.block) })
	mgr := libManager(t, base, libName)
	mgr.Libraries = host
	wantRefused(t, start(mgr, "builder"))
	deadline := time.Now().Add(time.Second)
	for host.reads.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	mgr.ClearPlacementRefusal("acme", "squad", "builder")
	wantRefused(t, start(mgr, "builder"))
	deadline = time.Now().Add(200 * time.Millisecond)
	for host.reads.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := host.reads.Load(); got != 1 {
		t.Fatalf("checks in flight after a clear = %d, want 1", got)
	}
}
