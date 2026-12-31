package config

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Save replaces config.yaml rather than writing over it, so a write that stops
// part way leaves the old file and not half of the new one.
func TestSaveReplacesTheFileWhole(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MARVEL_HOME", "")
	path := filepath.Join(home, ".marvel", "config.yaml")
	if err := Save(&Config{CurrentCluster: "local", Clusters: []Cluster{{Name: "local"}}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	if err := Save(&Config{CurrentCluster: "other", Clusters: []Cluster{{Name: "other"}}}); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(held)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(before) {
		t.Errorf("Save wrote over the file a reader held:\n%s", got)
	}
}

// A file the user made read-only stays: the rename needs only a writable
// folder, so Save asks the file.
func TestSaveRefusesAReadOnlyFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MARVEL_HOME", "")
	path := filepath.Join(home, ".marvel", "config.yaml")
	if err := Save(&Config{CurrentCluster: "local"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Config{CurrentCluster: "other"}); err == nil {
		t.Error("Save replaced a read-only config")
	}
}
