package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTwoLinksToOneMissingFileNameOnePath(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"folder-link": real,
		"a":           filepath.Join(dir, "real", "new.yaml"),
		"b":           filepath.Join(dir, "folder-link", "new.yaml"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	a, aerr := linkTarget(filepath.Join(dir, "a"))
	b, berr := linkTarget(filepath.Join(dir, "b"))
	if aerr != nil || berr != nil || a != b {
		t.Errorf("targets = %q (%v) and %q (%v), want one", a, aerr, b, berr)
	}
}

// The system refuses a path through a folder that is not there, so removing
// ".." by text would write a file the link does not name.
func TestALinkThroughAMissingFolderIsAnError(t *testing.T) {
	path := fileHome(t, "clusters: []\n")
	other := filepath.Join(filepath.Dir(path), "other.yaml")
	if err := os.Symlink("missing/../other.yaml", path+".next"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".next", path); err != nil {
		t.Fatal(err)
	}
	if err := Update(func(c *Config, _ error) error { return nil }); err == nil {
		t.Error("the change was reported written")
	}
	if _, err := os.Lstat(other); err == nil {
		t.Error("a file the link does not name was written")
	}
}

func TestAFirstConfigBehindALinkIsCreated(t *testing.T) {
	path := fileHome(t, "")
	home := filepath.Dir(filepath.Dir(path))
	if err := os.Mkdir(filepath.Join(home, "dots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../dots/config.yaml", path+".next"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".next", path); err != nil {
		t.Fatal(err)
	}
	if err := EditCompanies(func(e *CompaniesEdit) error { return e.SetVar("a", "b") }); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(home, "dots", "config.yaml")); !strings.Contains(got, "a: b") {
		t.Errorf("file = %q", got)
	}
}

func TestAFolderThatCannotBeWrittenIsNamed(t *testing.T) {
	path := fileHome(t, "clusters: []\n")
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "the folder " + real + " must be writable"
	if err := Update(func(*Config, error) error { return nil }); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("with no lock file: err = %v", err)
	}
	if err := writeWhole(path, []byte("x")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("writing: err = %v", err)
	}
}
