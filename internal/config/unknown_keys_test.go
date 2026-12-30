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
