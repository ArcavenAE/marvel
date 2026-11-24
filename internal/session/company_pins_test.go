package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
)

// Step 1 of the build order in docs/design/companies.md: a team's company pin
// is resolved at launch, and the session records what it resolved.

const (
	pinLibName = "acme-roles"
	pinLibVer  = "2026-11-01-ecc28ac"
)

// pinDefs is a definitions library that decodes. Resolve reads the bytes of
// its company.toml and nothing else, so the launch tests need no definition
// files.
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

func pinManager(t *testing.T, env *pinEnv, teamLine string) *Manager {
	t.Helper()
	mgr := &Manager{
		store:         api.NewStore(),
		adapters:      runtime.NewRegistry(),
		ProjectionDir: t.TempDir(),
		Events:        events.NewRing(16),
		CompanyEnv:    env,
	}
	mgr.adapters.Register(&placementSpy{})
	m, err := api.ParseManifestBytes([]byte(strings.Replace(pinManifestFmt, "%s", teamLine, 1)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return mgr
}

// Given a team that pins a version no root holds, when a role launches, then
// the launch is refused and names the roots it read.
func TestPlanLaunchRefusesACompanyPinNoRootHolds(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	env := &pinEnv{roots: []string{root}}
	mgr := pinManager(t, env, `company = "acme-roles@2026-11-01-ecc28ac"`)
	plan := mgr.planLaunch(sessionFor("reviewer", "placementspy"))
	if plan.companyRefusal == "" {
		t.Fatal("companyRefusal is empty: a pin held by no root must refuse the launch")
	}
	for _, want := range []string{pinLibName, pinLibVer, root} {
		if !strings.Contains(plan.companyRefusal, want) {
			t.Errorf("companyRefusal = %q, want it to name %q", plan.companyRefusal, want)
		}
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
	mgr := pinManager(t, &pinEnv{roots: []string{root}}, `company = "acme-roles@2026-11-01-ecc28ac"`)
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
	mgr := pinManager(t, &pinEnv{roots: []string{root}}, `company = "acme-roles"`)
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
