package config

import (
	"os"
	"strings"
	"testing"
)

// A release that rewrites config.yaml keeps what a newer one put there.
func TestSaveKeepsKeysItDoesNotKnow(t *testing.T) {
	t.Setenv("MARVEL_HOME", t.TempDir())
	path, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	src := "clusters:\n  - name: local\n    library_folders: [/opt/lib]\ncurrent_cluster: local\ntool_paths:\n  git: /usr/bin/git\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"library_folders", "/opt/lib", "tool_paths", "/usr/bin/git"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("saved config lost %s:\n%s", want, b)
		}
	}
}

// A removed cluster stays removed, and the kept one keeps its own keys.
func TestSaveKeepsUnknownKeysWithTheirCluster(t *testing.T) {
	t.Setenv("MARVEL_HOME", t.TempDir())
	path, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	src := "current_cluster: a\nclusters:\n  - name: a\n    of_a: 1\n  - name: b\n    of_b: 2\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.CurrentCluster, cfg.Clusters = "b", cfg.Clusters[1:]
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "of_b") || strings.Contains(string(b), "of_a") {
		t.Errorf("saved config = %s, want of_b kept and of_a gone with its cluster", b)
	}
}

// seat_env writes itself through its own type, which must not drop a key.
func TestSaveKeepsAnUnknownSeatEnvKey(t *testing.T) {
	t.Setenv("MARVEL_HOME", t.TempDir())
	path, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	src := "clusters:\n  - name: local\n    seat_env:\n      unset: [FOO]\n      path_append: [/opt/bin]\ncurrent_cluster: local\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"FOO", "path_append", "/opt/bin"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("saved config lost %s:\n%s", want, b)
		}
	}
}
