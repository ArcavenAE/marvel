package config

import (
	"os"
	"path/filepath"
	"testing"
)

// The net under the named refusals: an edit that would change more of the
// config than it says is not written.
func TestAnEditThatChangesMoreThanItAsksIsRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MARVEL_HOME", "")
	path := filepath.Join(home, ".marvel", "config.yaml")
	if err := Save(&Config{CurrentCluster: "local"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = EditCompanies(func(e *CompaniesEdit) error {
		if err := put(e.block, "surprise", "x"); err != nil {
			return err
		}
		return e.SetVar("a", "b")
	})
	after, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if err == nil || string(after) != string(before) {
		t.Errorf("err = %v, file:\n%s", err, after)
	}
}
