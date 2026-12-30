package company

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/requiretool"
	"gopkg.in/yaml.v3"
)

// The tests in this file have the real sideshow install two made-up libraries,
// and have this package read what it wrote. They prove that the two tools agree
// on the layout, the version names and the tree hash. CI shows this on Linux
// only: no macOS job runs this package.

const (
	installedRole = "roles/builder--steady.md"
	installedTmpl = "templates/cast.txt"
)

// envWithoutGit is the process environment with every GIT_* variable removed,
// so a git hook that runs the suite cannot point a command at its repository,
// and with the machine-wide git config turned off, so its hooks and templates
// are not used.
func envWithoutGit(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	return append(append(env, "GIT_CONFIG_NOSYSTEM=1"), extra...)
}

func runIn(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s in %s: %v\n%s", name, strings.Join(args, " "), dir, err, out)
	}
	return string(out)
}

// orderPair adds two files whose paths sort by bytes in a different order from
// the one a folder walk visits them in, so a tree hash that does not sort its
// entries differs from one that does.
func orderPair(files map[string]string) map[string]string {
	files["x/builder.md"] = "A made-up note beside a folder.\n"
	files["x/builder/note.md"] = "A made-up note inside it.\n"
	return files
}

// commitLibrary writes files into a new scratch repository, commits them, and
// returns the folder with the version sideshow gives an unversioned library.
func commitLibrary(t *testing.T, files map[string]string) (dir, commitVersion string) {
	t.Helper()
	dir = t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := envWithoutGit()
	runIn(t, dir, env, "git", "init", "-q")
	runIn(t, dir, env, "git", "add", "-A")
	// Unsigned on purpose: a throwaway commit in a scratch repository that is
	// never pushed (operator ruling of 2026-11-20).
	runIn(t, dir, env, "git", "-c", "commit.gpgsign=false", "-c", "user.name=fixture",
		"-c", "user.email=fixture@example.invalid", "commit", "-q", "-m", "fixture")
	date, sha, ok := strings.Cut(strings.TrimSpace(runIn(t, dir, env, "git", "log", "-1", "--format=%cs %H")), " ")
	if !ok || len(sha) < 7 {
		t.Fatalf("git log of %s: date %q, commit %q", dir, date, sha)
	}
	return dir, date + "-" + sha[:7]
}

// writableOnCleanup gives the owner write access back under dir before the
// testing package removes it: sideshow freezes what it installs.
func writableOnCleanup(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
}

type installed struct {
	root           string // the company root, $SIDESHOW_HOME/packs
	defsVersion    string
	recipesVersion string
	recorded       map[string]string // library name to its tree_sha256
}

func installLibraries(t *testing.T) installed {
	t.Helper()
	sideshow := requiretool.Path(t, "sideshow")

	role := "# A made-up role\n\nKeep the workbench tidy.\n"
	sum := sha256.Sum256([]byte(role))
	defs := replaceOnce(t, goodDefs, "version = \""+libVer+"\"\n", "")
	defs = replaceOnce(t, defs, "sha256 = \""+hex64+"\"", "sha256 = \""+hex.EncodeToString(sum[:])+"\"")
	defsSrc, defsVersion := commitLibrary(t, orderPair(map[string]string{
		"company.toml": defs,
		installedRole:  role,
		installedTmpl:  "You are starting a made-up seat.\n",
	}))
	recipesSrc, _ := commitLibrary(t, orderPair(map[string]string{
		"company.toml":          goodRecs,
		"recipes/bus-seat.toml": strings.Replace(goodRecipe, `, "notes"]`, "]", 1),
	}))

	home, sideshowHome := t.TempDir(), t.TempDir()
	writableOnCleanup(t, sideshowHome)
	env := envWithoutGit("HOME="+home, "SIDESHOW_HOME="+sideshowHome, "CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"))
	install := exec.Command(sideshow, "install", libName, "--from", defsSrc)
	install.Dir, install.Env = home, env
	if out, err := install.CombinedOutput(); err != nil {
		// A sideshow from before it could install a library has nothing to
		// compare with. Where the environment promises sideshow, that fails.
		if !requiretool.IsRequired("sideshow") && strings.Contains(string(out), "does not look like a sideshow-installable pack") {
			t.Skipf("%s cannot install a library:\n%s", sideshow, out)
		}
		t.Fatalf("install %s: %v\n%s", libName, err, out)
	}
	runIn(t, home, env, sideshow, "install", recName, "--from", recipesSrc)

	data, err := os.ReadFile(filepath.Join(sideshowHome, "registry.yaml"))
	if err != nil {
		t.Fatalf("read the registry sideshow wrote: %v", err)
	}
	var reg struct {
		Packs []struct {
			Name       string            `yaml:"name"`
			TreeSHA256 map[string]string `yaml:"tree_sha256"`
		} `yaml:"packs"`
	}
	if err := yaml.Unmarshal(data, &reg); err != nil {
		t.Fatalf("parse the registry sideshow wrote: %v\n%s", err, data)
	}
	in := installed{
		root:           filepath.Join(sideshowHome, "packs"),
		defsVersion:    defsVersion,
		recipesVersion: recVer,
		recorded:       map[string]string{},
	}
	versions := map[string]string{libName: defsVersion, recName: recVer}
	for _, p := range reg.Packs {
		in.recorded[p.Name] = p.TreeSHA256[versions[p.Name]]
	}
	for name, version := range versions {
		if in.recorded[name] == "" {
			t.Fatalf("registry records no tree_sha256 for %s %s:\n%s", name, version, data)
		}
	}
	return in
}

func installedEnv(root string) *fakeEnv {
	return &fakeEnv{
		roots:   []string{root},
		version: "0.9.0",
		tools:   map[string]string{"stub-shim": "/nowhere/shim", "stub-preflight": "/nowhere/preflight"},
		vars:    map[string]string{"bus.global_domain": "example"},
	}
}

// resolveBoth resolves the two libraries in root, by exact version when the
// versions are given and through current when they are empty.
func resolveBoth(t *testing.T, root, defsVersion, recipesVersion string) (defs, recipes Library) {
	t.Helper()
	env := installedEnv(root)
	defs, err := Resolve(env, Pin{Team: "core", Key: "company", Name: libName, Version: defsVersion})
	if err != nil {
		t.Fatalf("resolve %s %q: %v", libName, defsVersion, err)
	}
	recipes, err = Resolve(env, Pin{Team: "core", Key: "recipes", Name: recName, Version: recipesVersion})
	if err != nil {
		t.Fatalf("resolve %s %q: %v", recName, recipesVersion, err)
	}
	return defs, recipes
}

func checkInstalled(root string, defs, recipes Library) (*Result, error) {
	return Check(installedEnv(root), Request{
		Team:       "core",
		Role:       "builder",
		Definition: "role/builder--steady",
		Company:    defs,
		Recipes:    recipes,
		Recipe:     "bus-seat",
		Params:     map[string]string{"scope": "bench"},
		Pred:       testPred(),
	})
}

// changedCopy copies the company root, rewrites one file of the definitions
// library in the copy, and returns the copy.
func changedCopy(t *testing.T, in installed, rel, old, new string) string {
	t.Helper()
	root := t.TempDir()
	writableOnCleanup(t, root)
	if err := os.CopyFS(root, os.DirFS(in.root)); err != nil {
		t.Fatalf("copy the installed root: %v", err)
	}
	p := filepath.Join(root, libName, in.defsVersion, filepath.FromSlash(rel))
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	changed := replaceOnce(t, string(data), old, new)
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSideshowInstalledLibrariesResolveAndCheck(t *testing.T) {
	in := installLibraries(t)

	for _, tc := range []struct{ name, defs, recipes string }{
		{"by exact version", in.defsVersion, in.recipesVersion},
		{"through current", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defs, recipes := resolveBoth(t, in.root, tc.defs, tc.recipes)
			if defs.Version != in.defsVersion || recipes.Version != in.recipesVersion {
				t.Fatalf("resolved %s and %s, want %s and %s",
					defs.Version, recipes.Version, in.defsVersion, in.recipesVersion)
			}
			res, err := checkInstalled(in.root, defs, recipes)
			if err != nil {
				t.Fatalf("check the installed libraries: %v", err)
			}
			if res.CompanyHash != in.recorded[libName] {
				t.Errorf("definitions tree hash = %s, sideshow recorded %s", res.CompanyHash, in.recorded[libName])
			}
			if res.RecipesHash != in.recorded[recName] {
				t.Errorf("recipes tree hash = %s, sideshow recorded %s", res.RecipesHash, in.recorded[recName])
			}
		})
	}

	// Check does not read a template's bytes, so only the recorded hash shows
	// this change.
	t.Run("changed template", func(t *testing.T) {
		root := changedCopy(t, in, installedTmpl, "seat.", "seat!")
		defs, recipes := resolveBoth(t, root, in.defsVersion, in.recipesVersion)
		res, err := checkInstalled(root, defs, recipes)
		if err != nil {
			t.Fatalf("check after a template change: %v", err)
		}
		if res.CompanyHash == in.recorded[libName] {
			t.Errorf("definitions tree hash still equals the recorded %s after a byte changed", res.CompanyHash)
		}
	})

	t.Run("changed role file", func(t *testing.T) {
		root := changedCopy(t, in, installedRole, "tidy.", "tidy!")
		defs, recipes := resolveBoth(t, root, in.defsVersion, in.recipesVersion)
		_, err := checkInstalled(root, defs, recipes)
		wantRefusal(t, err, "N16", "company "+libName+"@"+in.defsVersion+": "+installedRole+
			": sha256 does not match the index entry role/builder--steady")
	})

	t.Run("edited version", func(t *testing.T) {
		root := changedCopy(t, in, "company.toml",
			"version = \""+in.defsVersion+"\"", "version = \"9.9.9\"")
		defs, recipes := resolveBoth(t, root, in.defsVersion, in.recipesVersion)
		_, err := checkInstalled(root, defs, recipes)
		wantRefusal(t, err, "N5", "company "+libName+"@"+in.defsVersion+
			": company.toml: version \"9.9.9\" does not equal its directory \""+in.defsVersion+"\"")
	})

	t.Run("pin of a version that is not installed", func(t *testing.T) {
		_, err := Resolve(installedEnv(in.root), exactPin(libName, "9.9.9"))
		wantRefusal(t, err, "2", "team core: company pin "+libName+"@9.9.9 is not installed in any root; "+
			"marvel does not fall back to current "+rootsSuffix(in.root))
	})
}
