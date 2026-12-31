package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A write that cannot be made leaves the file as it was and no temp file.
func TestAWriteThatFailsLeavesTheFileAndNoTemp(t *testing.T) {
	for name, arrange := range map[string]func(t *testing.T, dir string){
		"folder not writable": func(t *testing.T, dir string) {
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		},
		"rename fails": func(t *testing.T, _ string) {
			renameFile = func(string, string) error { return errors.New("no rename") }
			t.Cleanup(func() { renameFile = os.Rename })
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			arrange(t, dir)
			if err := writeWhole(path, []byte("new")); err == nil {
				t.Error("writeWhole reported success")
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != "old" {
				t.Errorf("file = %q (err %v), want old", got, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Errorf("folder holds %v (err %v), want only config.yaml", entries, err)
			}
		})
	}
}
