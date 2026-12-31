package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/arcavenae/marvel/internal/paths"
)

// The command wires cp, or a live daemon refuses every call with no audit line.
func TestDaemonCommandWiresCP(t *testing.T) {
	got := runDaemonCmdForOptions(t).CP
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	user, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy := "/etc/marvel/cp.toml"
	if runtime.GOOS == "darwin" {
		// /etc is a link there, and the path must be its own real path (A1).
		policy = "/private/etc/marvel/cp.toml"
	}
	// The host seam is for tests: the command asks the real host (A1).
	if got.Host != nil {
		t.Errorf("the command sets a host seam for the policy checks: %+v", got.Host)
	}
	for name, pair := range map[string][2]string{
		"policy path":   {got.PolicyPath, policy},
		"audit file":    {got.AuditFile, filepath.Join(layout.LogDir(), "cp-audit.jsonl")},
		"home":          {got.Home, layout.Home},
		"run directory": {got.RunDir, layout.RunDir()},
		"company store": {got.CompanyStore, filepath.Join(user, ".local", "share", "marvel", "companies")},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s = %q, want %q", name, pair[0], pair[1])
		}
	}
}
