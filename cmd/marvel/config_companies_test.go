package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemon"
)

// The commands that write the client config's companies block
// (docs/design/companies.md, "Checking a role's libraries").

// runConfigCmd runs `marvel config <args>` under a parent, as the binary does,
// and returns what it printed.
func runConfigCmd(args ...string) (string, error) {
	root := &cobra.Command{Use: "marvel", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(configCmd())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"config"}, args...))
	err := root.Execute()
	return out.String(), err
}

// configHome points the layout at a temp home holding text as config.yaml.
func configHome(t *testing.T, text string) (home, path string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MARVEL_HOME", "")
	t.Setenv("MARVEL_SOCKET", "")
	path = filepath.Join(home, ".marvel", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, path
}

const plainConfig = "clusters:\n    - name: local\ncurrent_cluster: local\n"

func companiesNow(t *testing.T) config.Companies {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg.Companies
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// mustRefuse fails unless the command errs naming want and leaves the file as
// it was.
func mustRefuse(t *testing.T, path, want string, args ...string) {
	t.Helper()
	before := fileText(t, path)
	_, err := runConfigCmd(args...)
	if err == nil {
		t.Errorf("config %s: accepted, want a refusal", strings.Join(args, " "))
	} else if !strings.Contains(err.Error(), want) {
		t.Errorf("config %s: refusal %q does not name %q", strings.Join(args, " "), err, want)
	}
	if after := fileText(t, path); after != before {
		t.Errorf("config %s: a refused command changed the file:\n%s", strings.Join(args, " "), after)
	}
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runConfigCmd(args...)
	if err != nil {
		t.Fatalf("config %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func TestToolPathSetByCommandIsTheOneTheStartReads(t *testing.T) {
	configHome(t, plainConfig)
	mustRun(t, "tools", "set", "director-mcp", "/opt/tools/director-mcp")
	// Read where the daemon's session manager reads at a start.
	if got, ok := daemon.NewLibraryHost().Tool("director-mcp"); !ok || got != "/opt/tools/director-mcp" {
		t.Errorf("the start reads tool director-mcp = %q, %t after set, want /opt/tools/director-mcp", got, ok)
	}
}

func TestRelativeToolPathIsRefused(t *testing.T) {
	_, path := configHome(t, plainConfig)
	mustRefuse(t, path, "bin/director-mcp", "tools", "set", "director-mcp", "bin/director-mcp")
}

func TestVarSetByCommandIsKept(t *testing.T) {
	configHome(t, plainConfig)
	mustRun(t, "vars", "set", "bus.global_domain", "hub")
	if got := companiesNow(t).Vars["bus.global_domain"]; got != "hub" {
		t.Errorf("var bus.global_domain = %q after set, want hub", got)
	}
}

func TestLibraryFolderIsAddedAndRemoved(t *testing.T) {
	home, _ := configHome(t, plainConfig)
	a, b := filepath.Join(home, "libs-a"), filepath.Join(home, "libs-b")
	for _, d := range []string{a, b} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mustRun(t, "companies", "add", a)
	mustRun(t, "companies", "add", b)
	mustRun(t, "companies", "add", a)
	if got := companiesNow(t).Roots; !slices.Equal(got, []string{a, b}) {
		t.Errorf("roots = %v after adding %s, %s and %s again", got, a, b, a)
	}
	mustRun(t, "companies", "remove", a)
	if got := companiesNow(t).Roots; !slices.Equal(got, []string{b}) {
		t.Errorf("roots = %v after removing %s, want only %s", got, a, b)
	}
}

func TestLibraryFolderThatCannotBeUsedIsRefused(t *testing.T) {
	home, path := configHome(t, plainConfig)
	missing := filepath.Join(home, "no-such-folder")
	mustRefuse(t, path, missing, "companies", "add", missing)
	file := filepath.Join(home, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, path, file, "companies", "add", file)
	mustRefuse(t, path, "libs", "companies", "add", "libs")
	mustRefuse(t, path, missing, "companies", "remove", missing)
}

func TestLibraryIsAcceptedAndDropped(t *testing.T) {
	configHome(t, plainConfig)
	h := strings.Repeat("a1", 32)
	mustRun(t, "companies", "accept", "acme-roles", "2026-11-01-ecc28ac", h)
	got := companiesNow(t).Accepted
	if len(got) != 1 || got[0].Name != "acme-roles" || got[0].Version != "2026-11-01-ecc28ac" || got[0].Hash != h {
		t.Fatalf("accepted = %+v after accept", got)
	}
	mustRun(t, "companies", "drop", "acme-roles", "2026-11-01-ecc28ac", h)
	if got := companiesNow(t).Accepted; len(got) != 0 {
		t.Errorf("accepted = %+v after drop, want none", got)
	}
}

func TestAcceptRefusesAHashThatIsNotTheInstalledOne(t *testing.T) {
	home, path := configHome(t, plainConfig)
	root := filepath.Join(home, "libs")
	dir := filepath.Join(root, "acme-roles", "v1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "company.toml"), []byte("name = \"acme-roles\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	real, err := company.TreeHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, "companies", "add", root)
	mustRefuse(t, path, real, "companies", "accept", "acme-roles", "v1", strings.Repeat("0", 64))
	mustRefuse(t, path, "abc123", "companies", "accept", "acme-roles", "v1", "abc123")
}

func TestSpawnLogSetByCommandIsKept(t *testing.T) {
	_, path := configHome(t, plainConfig)
	mustRun(t, "companies", "spawn-log", "~/.local/state/marvel/spawn.log")
	if got := companiesNow(t).SpawnLog; got != "~/.local/state/marvel/spawn.log" {
		t.Errorf("spawn_log = %q after set", got)
	}
	mustRefuse(t, path, "logs/spawn.log", "companies", "spawn-log", "logs/spawn.log")
}

func TestEachHostSettingHasAWayToShowItsPresentValue(t *testing.T) {
	h := strings.Repeat("b2", 32)
	configHome(t, plainConfig+`companies:
    roots: [/srv/libs]
    accepted:
        - {name: acme-roles, version: v1, hash: `+h+`}
    tools: {director-mcp: /opt/tools/director-mcp}
    vars: {bus.global_domain: hub}
    spawn_log: /var/log/spawn.log
`)
	for args, want := range map[string][]string{
		"companies list": {"/srv/libs", "acme-roles", "v1", h, "/var/log/spawn.log"},
		"tools list":     {"director-mcp", "/opt/tools/director-mcp"},
		"vars list":      {"bus.global_domain", "hub"},
	} {
		out, err := runConfigCmd(strings.Fields(args)...)
		if err != nil {
			t.Errorf("config %s: %v", args, err)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("config %s does not show %q:\n%s", args, w, out)
			}
		}
	}
}

func TestSettingAValueKeepsEveryOtherSettingAndComment(t *testing.T) {
	_, path := configHome(t, `# hosts of this fleet
clusters:
    - name: local
      later_cluster_key: kept-1 # why it is set
current_cluster: local
later_top_key:
    nested: kept-2
companies:
    # accepted after review
    later_companies_key: kept-3
    vars: {other: kept-4}
`)
	mustRun(t, "tools", "set", "director-mcp", "/opt/tools/director-mcp")
	got := fileText(t, path)
	for _, want := range []string{
		"/opt/tools/director-mcp", "# hosts of this fleet", "kept-1", "# why it is set",
		"kept-2", "# accepted after review", "kept-3", "kept-4",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("after tools set the file lacks %q:\n%s", want, got)
		}
	}
}

// The file is replaced, not written over: a reader that already holds it sees
// the old bytes to the end, so a write that stops part way leaves no half file.
func TestSettingAValueReplacesTheFileWhole(t *testing.T) {
	_, path := configHome(t, plainConfig)
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	mustRun(t, "vars", "set", "a", "b")
	var old bytes.Buffer
	if _, err := old.ReadFrom(held); err != nil {
		t.Fatal(err)
	}
	if old.String() != plainConfig {
		t.Errorf("the file a reader held was written over:\n%s", old.String())
	}
	if got := companiesNow(t).Vars["a"]; got != "b" {
		t.Errorf("var a = %q after set, want b", got)
	}
}

func TestSettingAValueKeepsALinkedConfigLinked(t *testing.T) {
	home, path := configHome(t, plainConfig)
	target := filepath.Join(home, "dotfiles-config.yaml")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "vars", "set", "a", "b")
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("config.yaml is no longer a link (err %v)", err)
	}
	if !strings.Contains(fileText(t, target), "a: b") {
		t.Errorf("the link's target lacks the new value:\n%s", fileText(t, target))
	}
}

func TestCommandsRunAtOnceLoseNoWrite(t *testing.T) {
	configHome(t, plainConfig)
	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := runConfigCmd("vars", "set", fmt.Sprintf("v%d", i), "x"); err != nil {
				t.Errorf("set v%d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if got := len(companiesNow(t).Vars); got != n {
		t.Errorf("%d of %d values kept after %d commands at once", got, n, n)
	}
}

func TestAcceptRefusesASecondHashForAVersion(t *testing.T) {
	_, path := configHome(t, plainConfig)
	first, second := strings.Repeat("c3", 32), strings.Repeat("d4", 32)
	mustRun(t, "companies", "accept", "acme-roles", "v1", first)
	mustRefuse(t, path, "marvel config companies drop acme-roles v1 "+first,
		"companies", "accept", "acme-roles", "v1", second)
	before := fileText(t, path)
	mustRun(t, "companies", "accept", "acme-roles", "v1", first)
	if got := companiesNow(t).Accepted; len(got) != 1 || fileText(t, path) != before {
		t.Errorf("accepting the same entry again changed the list: %+v", got)
	}
}

func TestVarValuesComeBackAsTheyWereGiven(t *testing.T) {
	configHome(t, plainConfig)
	for name, value := range map[string]string{"n": "null", "t": "true", "z": "007", "e": "", "y": "a: b # c"} {
		mustRun(t, "vars", "set", name, value)
		got, ok := daemon.NewLibraryHost().Var(name)
		if !ok || got != value {
			t.Errorf("var %s = %q, %t after set %q", name, got, ok, value)
		}
		var raw struct {
			Companies struct {
				Vars map[string]any `yaml:"vars"`
			} `yaml:"companies"`
		}
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".marvel", "config.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if v, isText := raw.Companies.Vars[name].(string); !isText || v != value {
			t.Errorf("var %s is written as %#v, want the text %q (loaded %q)", name, raw.Companies.Vars[name], value, cfg.Companies.Vars[name])
		}
	}
}

func TestAConfigThatCannotBeReadIsLeftAlone(t *testing.T) {
	for name, text := range map[string]string{
		"unparsable":       "clusters: [\n",
		"second document":  plainConfig + "---\nlater: kept\n",
		"bad cluster name": "clusters:\n    - name: \"a b\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, path := configHome(t, text)
			mustRefuse(t, path, path, "vars", "set", "a", "b")
		})
	}
}

func TestAFirstSettingCreatesAWorkingConfig(t *testing.T) {
	_, path := configHome(t, plainConfig)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "vars", "set", "a", "b")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CurrentCluster != "local" || len(cfg.Clusters) != 1 || cfg.Clusters[0].Name != "local" || cfg.Companies.Vars["a"] != "b" {
		t.Errorf("config = %+v, want the local cluster, current_cluster local and var a", cfg)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("no config file after set: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("new file mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestAnExistingFileModeIsKept(t *testing.T) {
	_, path := configHome(t, plainConfig)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "vars", "set", "a", "b")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 || companiesNow(t).Vars["a"] != "b" {
		t.Errorf("mode = %v, want 0644 kept with the value set", fi.Mode().Perm())
	}
}

func TestAnEmptyCompaniesBlockTakesASetting(t *testing.T) {
	for name, block := range map[string]string{
		"no value":  "companies:\n",
		"flow maps": "companies:\n    tools: {}\n    vars:\n    roots: []\n",
	} {
		t.Run(name, func(t *testing.T) {
			home, _ := configHome(t, plainConfig+block)
			mustRun(t, "tools", "set", "x", "/opt/x")
			mustRun(t, "vars", "set", "a", "b")
			mustRun(t, "companies", "add", home)
			got := companiesNow(t)
			if got.Tools["x"] != "/opt/x" || got.Vars["a"] != "b" || !slices.Equal(got.Roots, []string{home}) {
				t.Errorf("companies = %+v", got)
			}
		})
	}
}

func TestAWrongVerbIsAnError(t *testing.T) {
	_, path := configHome(t, plainConfig)
	mustRefuse(t, path, "acept", "companies", "acept", "a", "v1", "x")
	mustRefuse(t, path, "sett", "tools", "sett", "a", "/b")
	mustRefuse(t, path, "sett", "vars", "sett", "a", "b")
}

func TestNamesAndAbsentEntriesAreRefused(t *testing.T) {
	_, path := configHome(t, plainConfig)
	h := strings.Repeat("e5", 32)
	mustRefuse(t, path, "a/b", "companies", "accept", "a/b", "v1", h)
	mustRefuse(t, path, "current", "companies", "accept", "acme-roles", "current", h)
	mustRefuse(t, path, "tree hash", "companies", "accept", "not-installed", "v1", "abc123")
	// A folder that exists from here, which the daemon would not find.
	home := os.Getenv("HOME")
	if err := os.Mkdir(filepath.Join(home, "rel-libs"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	mustRefuse(t, path, "not an absolute path", "companies", "add", "rel-libs")
	mustRefuse(t, path, "needs a name", "vars", "set", "", "x")
	mustRefuse(t, path, "/opt/x", "tools", "set", "", "/opt/x")
	mustRefuse(t, path, "not on the accepted list", "companies", "drop", "acme-roles", "v1", h)
}

func TestAnAnchoredValueIsNotChangedUnderItsAlias(t *testing.T) {
	_, path := configHome(t, plainConfig+"companies:\n    vars: {a: &x one, b: *x}\n")
	mustRefuse(t, path, "a carries", "vars", "set", "a", "two")
	_, path = configHome(t, plainConfig+"companies:\n    tools: &t\n        a: /opt/a\nlater: *t\n")
	mustRefuse(t, path, "tools carries", "tools", "set", "b", "/opt/b")
}

func TestAReadOnlyConfigIsNotReplaced(t *testing.T) {
	_, path := configHome(t, plainConfig)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, path, "read-only", "vars", "set", "a", "b")
}

func TestAcceptFindsTheExactEntryAmongTwoForAVersion(t *testing.T) {
	first, second := strings.Repeat("f6", 32), strings.Repeat("a7", 32)
	_, path := configHome(t, plainConfig+`companies:
    accepted:
        - {name: l, version: v1, hash: `+first+`}
        - {name: l, version: v1, hash: `+second+`}
`)
	before := fileText(t, path)
	mustRun(t, "companies", "accept", "l", "v1", second)
	if fileText(t, path) != before {
		t.Errorf("accepting a listed entry changed the file:\n%s", fileText(t, path))
	}
}

// A key that a YAML merge supplies would be replaced, not added to, by writing
// it beside the merge.
func TestAKeySuppliedByAMergeIsNotChanged(t *testing.T) {
	block := plainConfig + "defaults: &d {roots: [/a], tools: {old: /old}, spawn_log: /var/old.log}\ncompanies:\n    <<: *d\n"
	top := plainConfig + "defaults: &d {companies: {roots: [/a], tools: {old: /old}}}\n<<: *d\n"
	for name, tc := range map[string]struct {
		text, key string
		args      []string
	}{
		"block add":       {block, "roots", []string{"companies", "add", "HOME"}},
		"block set":       {block, "tools", []string{"tools", "set", "new", "/new"}},
		"block spawn log": {block, "spawn_log", []string{"companies", "spawn-log", "/var/new.log"}},
		"top add":         {top, "companies", []string{"companies", "add", "HOME"}},
		"top set":         {top, "companies", []string{"tools", "set", "new", "/new"}},
		"a list of merges": {
			plainConfig + "a: &a {vars: {v: x}}\nb: &b {roots: [/a]}\ncompanies:\n    <<: [*a, *b]\n",
			"roots",
			[]string{"companies", "add", "HOME"},
		},
		"a merged tool": {
			plainConfig + "defaults: &d {old: /old}\ncompanies:\n    tools:\n        <<: *d\n",
			"old",
			[]string{"tools", "set", "old", "/new"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, path := configHome(t, tc.text)
			args := slices.Clone(tc.args)
			if i := slices.Index(args, "HOME"); i >= 0 {
				args[i] = home
			}
			mustRefuse(t, path, tc.key+" comes from a YAML merge", args...)
		})
	}
}

func TestANewToolBesideAMergeInsideToolsIsSet(t *testing.T) {
	configHome(t, plainConfig+"defaults: &d {old: /old}\ncompanies:\n    tools:\n        <<: *d\n")
	mustRun(t, "tools", "set", "new", "/new")
	if got := companiesNow(t).Tools; got["old"] != "/old" || got["new"] != "/new" {
		t.Errorf("tools = %v, want old and new", got)
	}
}

// library writes one version folder under root.
func library(t *testing.T, root, name, version string) string {
	t.Helper()
	dir := filepath.Join(root, name, version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "company.toml"), []byte("name = \""+name+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAcceptRefusesANameHeldInTwoFolders(t *testing.T) {
	home, path := configHome(t, plainConfig)
	a, b := filepath.Join(home, "libs-a"), filepath.Join(home, "libs-b")
	hash, err := company.TreeHash(library(t, a, "acme", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	library(t, b, "acme", "v2")
	mustRun(t, "companies", "add", a)
	mustRun(t, "companies", "add", b)
	mustRefuse(t, path, a+" and "+b, "companies", "accept", "acme", "v1", hash)
}

func TestAcceptDoesNotTakeALinkedCompanyFile(t *testing.T) {
	home, _ := configHome(t, plainConfig)
	root := filepath.Join(home, "libs")
	toml := filepath.Join(library(t, root, "beta", "v1"), "company.toml")
	real := filepath.Join(home, "elsewhere.toml")
	if err := os.Rename(toml, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, toml); err != nil {
		t.Fatal(err)
	}
	// A second version keeps the name held, so only v1's link decides.
	library(t, root, "beta", "v2")
	mustRun(t, "companies", "add", root)
	out := mustRun(t, "companies", "accept", "beta", "v1", strings.Repeat("9", 64))
	if !strings.Contains(out, "was not checked") {
		t.Errorf("a version a start would not read was compared: %q", out)
	}
}

func TestAcceptSaysWhenACopyCouldNotBeRead(t *testing.T) {
	home, _ := configHome(t, plainConfig)
	root := filepath.Join(home, "libs")
	dir := library(t, root, "gamma", "v1")
	mustRun(t, "companies", "add", root)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	out := mustRun(t, "companies", "accept", "gamma", "v1", strings.Repeat("8", 64))
	if !strings.Contains(out, "could not be read") || strings.Contains(out, "in no library folder") {
		t.Errorf("output = %q, want it to say the copy could not be read", out)
	}
}
