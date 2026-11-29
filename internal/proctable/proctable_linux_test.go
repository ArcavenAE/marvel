//go:build linux

package proctable

import (
	"os"
	"path/filepath"
	"testing"
)

func writeStat(t *testing.T, root, pid, content string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProcessGoneTellsGoneFromLive(t *testing.T) {
	root := t.TempDir()
	old := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = old })

	writeStat(t, root, "10", "10 (tmux: server) S 1 10 10 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n")
	writeStat(t, root, "11", "11 (tmux: client) Z 1 11 11 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n")

	if processGone(10) {
		t.Error("processGone(10) = true for a sleeping process in the table")
	}
	if !processGone(11) {
		t.Error("processGone(11) = false for a zombie")
	}
	if !processGone(12) {
		t.Error("processGone(12) = false for a pid with no entry")
	}
}

func TestParseStatBoundsTTYNr(t *testing.T) {
	if _, err := parseStat("1 (x) S 1 1 1 4294967296 1\n"); err == nil {
		t.Error("parseStat accepted a tty_nr wider than 32 bits")
	}
	if _, err := parseStat("1 (x) S 1 1 1 -1 1\n"); err != nil {
		t.Errorf("parseStat rejected a negative tty_nr: %v", err)
	}
}
