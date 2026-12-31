package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fileHome points the layout at a temp home whose config.yaml holds text.
func fileHome(t *testing.T, text string) (path string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MARVEL_HOME", "")
	path = filepath.Join(home, ".marvel", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The decoded list skips an empty line, so its index is not the file's.
func TestTheEntryNamedIsTheOneRemoved(t *testing.T) {
	text := "companies:\n    roots:\n        -\n        - /a\n        - /b\n    accepted:\n        -\n        - {name: a, version: v, hash: h1}\n        - {name: b, version: v, hash: h2}\n"
	fileHome(t, text)
	if err := EditCompanies(func(e *CompaniesEdit) error {
		return e.RemoveRoot(slices.Index(e.Now.Roots, "/b"))
	}); err != nil {
		t.Fatalf("remove /b: %v", err)
	}
	if err := EditCompanies(func(e *CompaniesEdit) error { return e.Drop(1) }); err != nil {
		t.Fatalf("drop b: %v", err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Companies
	if !slices.Equal(c.Roots, []string{"/a"}) || len(c.Accepted) != 1 || c.Accepted[0].Name != "a" {
		t.Errorf("roots = %v, accepted = %+v; want /a and a", c.Roots, c.Accepted)
	}
}

// A relative link is read from the folder it is really in.
func TestARelativeLinkInALinkedFolderIsFollowed(t *testing.T) {
	for name, write := range map[string]func() error{
		"an edit": func() error {
			return EditCompanies(func(e *CompaniesEdit) error { return e.AddRoot("/b") })
		},
		"a cluster change": func() error {
			return Update(func(c *Config, _ error) error { return c.AddCluster("x", "/run/x.sock", "") })
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("MARVEL_HOME", "")
			for _, d := range []string{"data/dots/marvel", "data/dots/shared", "shared"} {
				if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			real := filepath.Join(home, "data/dots/shared/config.yaml")
			if err := os.WriteFile(real, []byte("clusters: []\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(home, "data/dots/marvel"), filepath.Join(home, ".marvel")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../shared/config.yaml", filepath.Join(home, "data/dots/marvel/config.yaml")); err != nil {
				t.Fatal(err)
			}
			if err := write(); err != nil {
				t.Fatal(err)
			}
			if read(t, real) == "clusters: []\n" {
				t.Error("the linked file was not written")
			}
			for _, f := range []string{"shared/config.yaml", "shared/config.yaml.lock"} {
				if _, err := os.Lstat(filepath.Join(home, f)); err == nil {
					t.Errorf("%s was written in the wrong folder", f)
				}
			}
		})
	}
}

func TestAFileOfOnlyCommentsKeepsThem(t *testing.T) {
	path := fileHome(t, "# keep me\n# and me\n")
	err := EditCompanies(func(e *CompaniesEdit) error { return e.AddRoot("/a") })
	if got := read(t, path); !strings.Contains(got, "# keep me\n# and me") {
		t.Errorf("err = %v, comments lost:\n%s", err, got)
	}
}

func TestAHeldLockIsNotWaitedForWithoutEnd(t *testing.T) {
	path := fileHome(t, "clusters: []\n")
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	old := lockWait
	lockWait = 100 * time.Millisecond
	t.Cleanup(func() { lockWait = old })
	done := make(chan error, 1)
	go func() { done <- Update(func(*Config, error) error { return nil }) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "config.yaml.lock") {
			t.Errorf("err = %v, want a refusal naming the lock file", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("still waiting for the lock")
		_ = f.Close()
		if err := <-done; err != nil {
			t.Log(err)
		}
	}
}

// Run as another user, the rename would hand the file to that user.
func TestAnotherUsersConfigIsNotReplaced(t *testing.T) {
	path := fileHome(t, "clusters: []\n")
	old := callerUID
	callerUID = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { callerUID = old })
	err := EditCompanies(func(e *CompaniesEdit) error { return e.AddRoot("/a") })
	if err == nil || read(t, path) != "clusters: []\n" {
		t.Errorf("err = %v, file:\n%s", err, read(t, path))
	}
	if _, serr := os.Lstat(path + ".lock"); serr == nil {
		t.Error("a lock file was made in another user's config")
	}
	if err := Save(&Config{}); err == nil {
		t.Error("Save replaced another user's config")
	}
}
