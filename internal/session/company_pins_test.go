package session

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// Step 1 of the build order in docs/design/companies.md: a team's company pin
// is resolved at launch, and the session records what it resolved.

const (
	pinLibName = "acme-roles"
	pinLibVer  = "2026-11-01-ecc28ac"
)

// pinDefs is a definitions library that decodes. Resolve reads the bytes of
// its company.toml and nothing else, so the launch tests need no definition
// files. Its requires_marvel is 0.9.0 and pinEnv reports the running version
// "dev", which has no order, so the requirement passes unchecked (Result
// RequiresMarvel "unchecked: dev"). That is the reading these tests intend: no
// test here depends on marvel's own version, and none may turn into a
// requires_marvel refusal by accident.
const pinDefs = `name = "acme-roles"
version = "2026-11-01-ecc28ac"
kind = "definitions"
schema = 1
requires_marvel = "0.9.0"
definition_schema = 1
source = { url = "https://example.invalid/acme-roles.git", contents_tree = "0123456789012345678901234567890123456789", commit = "ecc28ac" }
`

// pinEnv is the company.Env a launch reads. It counts its reads so a test can
// tell a launch that read no root from one that read an empty list.
type pinEnv struct {
	roots     []string
	rootReads int
}

func (e *pinEnv) Roots() ([]string, error) {
	e.rootReads++
	return e.roots, nil
}
func (*pinEnv) Tool(string) (string, bool) { return "", false }
func (*pinEnv) Var(string) (string, bool)  { return "", false }
func (*pinEnv) MarvelVersion() string      { return "dev" }

const pinManifestFmt = `
[workspace]
name = "acme"

[[team]]
name = "squad"
%s

  [[team.role]]
  name = "reviewer"
  replicas = 1
%s

    [team.role.runtime]
    image = "placementspy"
    command = "placementspy"
`

// pinLibrary writes one version of the library under a fresh root and returns
// the root and the version directory.
func pinLibrary(t *testing.T) (root, verDir string) {
	t.Helper()
	root = t.TempDir()
	verDir = filepath.Join(root, pinLibName, pinLibVer)
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verDir, "company.toml"), []byte(pinDefs), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, verDir
}

func pinManager(t *testing.T, env *pinEnv, teamLine string) (*Manager, *placementSpy) {
	t.Helper()
	return pinManagerRole(t, env, teamLine, "")
}

// pinManagerRole is pinManager with one more line in the role's table.
func pinManagerRole(t *testing.T, env *pinEnv, teamLine, roleLine string) (*Manager, *placementSpy) {
	t.Helper()
	mgr := &Manager{
		store:         api.NewStore(),
		adapters:      runtime.NewRegistry(),
		ProjectionDir: t.TempDir(),
		Events:        events.NewRing(16),
	}
	if env != nil {
		mgr.CompanyEnv = env
	}
	spy := &placementSpy{}
	mgr.adapters.Register(spy)
	m, err := api.ParseManifestBytes([]byte(strings.Replace(strings.Replace(pinManifestFmt, "%s", teamLine, 1), "%s", roleLine, 1)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return mgr, spy
}

// Given a team that pins a version no root holds, when a role launches, then
// the launch is refused and names the roots it read.
func TestPlanLaunchRefusesACompanyPinNoRootHolds(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	env := &pinEnv{roots: []string{root}}
	mgr, spy := pinManager(t, env, `company = "acme-roles@2026-11-01-ecc28ac"`)
	plan := mgr.planLaunch(sessionFor("reviewer", "placementspy"))
	if plan.companyRefusal == "" {
		t.Fatal("companyRefusal is empty: a pin held by no root must refuse the launch")
	}
	for _, want := range []string{pinLibName, pinLibVer, root} {
		if !strings.Contains(plan.companyRefusal, want) {
			t.Errorf("companyRefusal = %q, want it to name %q", plan.companyRefusal, want)
		}
	}
	if spy.got != nil {
		t.Error("the adapter was asked to prepare a launch the pin refused")
	}
}

// Given a team that pins an exact version a root holds, when a role launches,
// then the session records name@version and the tree hash read at launch.
func TestPlanLaunchRecordsTheResolvedCompany(t *testing.T) {
	t.Parallel()
	root, verDir := pinLibrary(t)
	wantHash, err := company.TreeHash(verDir)
	if err != nil {
		t.Fatalf("tree hash: %v", err)
	}
	mgr, _ := pinManager(t, &pinEnv{roots: []string{root}}, `company = "acme-roles@2026-11-01-ecc28ac"`)
	sess := sessionFor("reviewer", "placementspy")
	plan := mgr.planLaunch(sess)
	if plan.companyRefusal != "" {
		t.Fatalf("companyRefusal = %q, want none for a pin a root holds", plan.companyRefusal)
	}
	if want := pinLibName + "@" + pinLibVer; sess.Company != want {
		t.Errorf("Session.Company = %q, want %q", sess.Company, want)
	}
	if sess.CompanyHash != wantHash {
		t.Errorf("Session.CompanyHash = %q, want %q", sess.CompanyHash, wantHash)
	}
}

// Given a name-only pin and a current link, when a role launches, then the
// session records the version current named, and a later launch after current
// moves records the new one while the first session's record stays.
func TestPlanLaunchResolvesANameOnlyPinThroughCurrent(t *testing.T) {
	t.Parallel()
	root, _ := pinLibrary(t)
	link := filepath.Join(root, pinLibName, "current")
	if err := os.Symlink(pinLibVer, link); err != nil {
		t.Fatal(err)
	}
	mgr, _ := pinManager(t, &pinEnv{roots: []string{root}}, `company = "acme-roles"`)
	first := sessionFor("reviewer", "placementspy")
	mgr.planLaunch(first)
	if want := pinLibName + "@" + pinLibVer; first.Company != want {
		t.Fatalf("Session.Company = %q, want %q: a name-only pin follows current", first.Company, want)
	}

	next := "2026-11-02-aaaaaaa"
	nextDir := filepath.Join(root, pinLibName, next)
	if err := os.MkdirAll(nextDir, 0o755); err != nil {
		t.Fatal(err)
	}
	moved := strings.NewReplacer(pinLibVer, next).Replace(pinDefs)
	if err := os.WriteFile(filepath.Join(nextDir, "company.toml"), []byte(moved), 0o644); err != nil {
		t.Fatal(err)
	}
	tmp := link + ".new"
	if err := os.Symlink(next, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, link); err != nil {
		t.Fatal(err)
	}
	second := sessionFor("reviewer", "placementspy")
	mgr.planLaunch(second)
	if want := pinLibName + "@" + next; second.Company != want {
		t.Errorf("after current moved, Session.Company = %q, want %q", second.Company, want)
	}
	if want := pinLibName + "@" + pinLibVer; first.Company != want {
		t.Errorf("the first session's record changed to %q, want %q: a running session never changes version", first.Company, want)
	}
}

// Given a team that pins nothing, when a role launches, then no root is read,
// no refusal is set, nothing is recorded on the session and the adapter's
// command is the one it always made. It guards a green that reads roots for
// every team; it passes against the stubs and stays green.
func TestPlanLaunchLeavesATeamWithNoPinAlone(t *testing.T) {
	t.Parallel()
	env := &pinEnv{roots: []string{t.TempDir()}}
	mgr, spy := pinManager(t, env, ``)
	sess := sessionFor("reviewer", "placementspy")
	plan := mgr.planLaunch(sess)
	if env.rootReads != 0 {
		t.Errorf("Roots was read %d times for a team with no company or recipes key, want 0", env.rootReads)
	}
	if plan.companyRefusal != "" {
		t.Errorf("companyRefusal = %q, want none", plan.companyRefusal)
	}
	if sess.Company != "" || sess.CompanyHash != "" {
		t.Errorf("Session.Company, CompanyHash = %q, %q, want both empty", sess.Company, sess.CompanyHash)
	}
	if spy.got == nil {
		t.Fatal("the adapter was not asked to prepare the launch")
	}
	// The baseline is the same manifest planned by a Manager that has no
	// company environment at all, which is how a launch ran before pins existed.
	base, _ := pinManager(t, nil, ``)
	basePlan := base.planLaunch(sessionFor("reviewer", "placementspy"))
	if plan.command != basePlan.command {
		t.Errorf("command = %q, want the baseline %q", plan.command, basePlan.command)
	}
	if !maps.Equal(plan.env, basePlan.env) {
		t.Errorf("env differs from the baseline: got %v, want %v", plan.env, basePlan.env)
	}
}

// Given a team that pins a recipes library no root holds, when a role
// launches, then the launch is refused under the recipes key and the adapter is
// not asked to prepare it.
func TestPlanLaunchRefusesARecipesPinNoRootHolds(t *testing.T) {
	t.Parallel()
	root, _ := pinLibrary(t)
	mgr, spy := pinManager(t, &pinEnv{roots: []string{root}}, `company = "acme-roles@2026-11-01-ecc28ac"
recipes = "acme-recipes@2026-11-01-b41d0e2"`)
	plan := mgr.planLaunch(sessionFor("reviewer", "placementspy"))
	if plan.companyRefusal == "" {
		t.Fatal("companyRefusal is empty: a recipes pin held by no root must refuse the launch")
	}
	for _, want := range []string{"recipes pin", "acme-recipes", "2026-11-01-b41d0e2", root} {
		if !strings.Contains(plan.companyRefusal, want) {
			t.Errorf("companyRefusal = %q, want it to name %q", plan.companyRefusal, want)
		}
	}
	if spy.got != nil {
		t.Error("the adapter was asked to prepare a launch the pin refused")
	}
}

// Given a company pin that resolves to a library of kind recipes and a role
// that names a definition, when it launches, then Check refuses it (the row for
// a pin of the wrong kind) and no spawn is made.
func TestPlanLaunchRunsCheckAndRefusesAPinOfTheWrongKind(t *testing.T) {
	t.Parallel()
	root, verDir := pinLibrary(t)
	wrong := strings.Replace(pinDefs, `kind = "definitions"`, `kind = "recipes"`, 1)
	if err := os.WriteFile(filepath.Join(verDir, "company.toml"), []byte(wrong), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr, spy := pinManagerRole(t, &pinEnv{roots: []string{root}}, `company = "acme-roles@2026-11-01-ecc28ac"`, `definition = "role/builder--steady"`)
	plan := mgr.planLaunch(sessionFor("reviewer", "placementspy"))
	if plan.companyRefusal == "" {
		t.Fatal("companyRefusal is empty: Check must refuse a company pin of kind recipes")
	}
	for _, want := range []string{"kind recipes", "company needs kind definitions"} {
		if !strings.Contains(plan.companyRefusal, want) {
			t.Errorf("companyRefusal = %q, want it to say %q", plan.companyRefusal, want)
		}
	}
	if spy.got != nil {
		t.Error("the adapter was asked to prepare a launch Check refused")
	}
}

// ParseManifestBytes tries YAML first, so a YAML manifest is the common path
// and has to carry the pin to the stored team.
func TestParseManifestBytesCarriesTheCompanyPinFromYAML(t *testing.T) {
	t.Parallel()
	const doc = `workspace:
  name: acme
teams:
  - name: squad
    company: acme-roles@2026-11-01-ecc28ac
    recipes: acme-recipes
    roles:
      - name: reviewer
        replicas: 1
        definition: role/builder--steady
        runtime:
          image: placementspy
          command: placementspy
`
	m, err := api.ParseManifestBytes([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	st := api.NewStore()
	if err := m.Apply(st); err != nil {
		t.Fatalf("apply: %v", err)
	}
	team, err := st.GetTeam("acme/squad")
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	if team.Company != "acme-roles@2026-11-01-ecc28ac" {
		t.Errorf("Team.Company = %q, want the YAML company key", team.Company)
	}
	if team.Recipes != "acme-recipes" {
		t.Errorf("Team.Recipes = %q, want the YAML recipes key", team.Recipes)
	}
	if len(team.Roles) != 1 || team.Roles[0].Definition != "role/builder--steady" {
		t.Errorf("Role.Definition = %+v, want the YAML definition key", team.Roles)
	}
}

// Given a pin no root holds and a standing harness home refusal and private
// directory refusal for the same role, when Create launches the role, then the
// launch is refused with one placement-refused event, leaves no session row and
// no pane, and the two standing refusals are still listed beside the pin's.
// planLaunch returns at the pin before the home and directory checks run, so
// Create must not clear refusals those checks did not re-judge.
func TestCreateKeepsStandingHomeAndDirRefusalsWhenThePinRefuses(t *testing.T) {
	t.Parallel()
	drv := fake.New()
	ring := events.NewRing(64)
	mgr := NewManager(api.NewStore(), drv)
	mgr.ProjectionDir = t.TempDir()
	mgr.Events = ring
	mgr.CompanyEnv = &pinEnv{roots: []string{t.TempDir()}}
	mgr.adapters.Register(&placementSpy{})
	m, err := api.ParseManifestBytes([]byte(strings.Replace(strings.Replace(pinManifestFmt, "%s", `company = "acme-roles@2026-11-01-ecc28ac"`, 1), "%s", "", 1)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatalf("apply: %v", err)
	}
	sess := sessionFor("reviewer", "placementspy")
	sess.WorkDir = t.TempDir()

	for _, standing := range []struct{ suffix, reason string }{
		{harnessHomeRefusalSuffix, RefusalHarnessHome},
		{privateDirRefusalSuffix, RefusalPrivateDir},
	} {
		mgr.refusedMu.Lock()
		mgr.noteRefusal(sess, sess.Workspace+"/"+sess.Team+"/"+sess.Role+standing.suffix, standing.reason,
			events.KindSessionPlacementRefused, "", "standing "+standing.reason)
		mgr.refusedMu.Unlock()
	}
	before := len(ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 0))

	err = mgr.Create(sess)
	if err == nil || !errors.Is(err, ErrPlacementRefused) {
		t.Fatalf("Create = %v, want an error wrapping ErrPlacementRefused", err)
	}
	if _, gerr := mgr.store.GetSession(sess.Key()); gerr == nil {
		t.Error("a refused spawn left a session record")
	}
	if n := drv.PaneCount(); n != 0 {
		t.Errorf("%d panes after a refused spawn, want none", n)
	}
	after := len(ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 0))
	if after-before != 1 {
		t.Errorf("%d placement-refused events from the refused Create, want exactly 1", after-before)
	}
	got := map[string]bool{}
	for _, r := range mgr.PlacementRefusals() {
		got[r.Reason] = true
	}
	for _, want := range []string{RefusalHarnessHome, RefusalPrivateDir, RefusalCompany} {
		if !got[want] {
			t.Errorf("standing refusals = %v, want %q listed", got, want)
		}
	}
}
