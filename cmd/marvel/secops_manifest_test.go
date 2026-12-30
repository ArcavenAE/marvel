package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// The secops demo reels (docs/design/secops-demo-reels.md) are tapes that type
// marvel commands at the seats of examples/secops.toml. A tape that types a
// command marvel does not have, or names a seat the manifest does not declare,
// would ship a broken demo. These tests catch both before any tape is recorded.

const (
	secopsManifest = "secops.toml"
	secopsWant     = "seat not declared"
)

// secopsSessionKey matches <workspace>/<team>-<role>-g<generation>-<index>.
var secopsSessionKey = regexp.MustCompile(`^([a-z][a-z0-9-]*)/([a-z][a-z0-9-]*)-g[0-9]+-([0-9]+)$`)

func loadSecopsManifest() (*api.Manifest, error) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", secopsManifest))
	if err != nil {
		return nil, fmt.Errorf("examples/%s cannot be read: %w", secopsManifest, err)
	}
	m, err := api.ParseManifestBytes(data)
	if err != nil {
		return nil, fmt.Errorf("examples/%s does not parse: %w", secopsManifest, err)
	}
	return m, nil
}

// secopsDeclares reports whether the manifest declares the seat that the
// session key names: its workspace, a team-role pair, and a replica index.
func secopsDeclares(m *api.Manifest, key string) bool {
	parts := secopsSessionKey.FindStringSubmatch(key)
	if parts == nil || parts[1] != m.Workspace.Name {
		return false
	}
	var index int
	if _, err := fmt.Sscanf(parts[3], "%d", &index); err != nil {
		return false
	}
	for _, team := range m.Teams {
		for _, role := range team.Roles {
			if parts[2] == team.Name+"-"+role.Name && index < role.Replicas {
				return true
			}
		}
	}
	return false
}

// resolveSecopsTape checks every marvel command the tape types. Each must be a
// subcommand of the marvel root, and each session key it names must be a seat
// the manifest declares. mErr is why the manifest is unavailable, if it is.
func resolveSecopsTape(tape string, m *api.Manifest, mErr error) error {
	known := map[string]bool{}
	for _, c := range newRootCmd().Commands() {
		known[c.Name()] = true
		for _, a := range c.Aliases {
			known[a] = true
		}
	}
	for _, cmd := range e1TapeCommands(tape) {
		fields := strings.Fields(cmd)
		if len(fields) < 2 || !known[fields[1]] {
			return fmt.Errorf("unknown subcommand in %q", cmd)
		}
		for _, f := range fields[2:] {
			key := strings.Trim(f, "\"'`")
			if secopsSessionKey.MatchString(key) {
				if mErr != nil {
					return fmt.Errorf("manifest unavailable, so %q cannot be checked: %w", key, mErr)
				}
				if !secopsDeclares(m, key) {
					return fmt.Errorf("%s: %q in %q", secopsWant, key, cmd)
				}
			}
		}
	}
	return nil
}

func TestSecopsManifestParses(t *testing.T) {
	m, err := loadSecopsManifest()
	if err != nil {
		t.Fatal(err)
	}
	if m.Workspace.Name != "secops" {
		t.Errorf("workspace is %q, want secops", m.Workspace.Name)
	}
}

// Reel 1 must exist (T5); reels 2 and 3 are checked as they arrive, so a tape
// that is absent is not a failure for them, and the fixture test below covers
// the resolver.
func TestSecopsTapeCommandsResolve(t *testing.T) {
	tapes, err := filepath.Glob(filepath.Join("..", "..", "docs", "media", "secops[0-9].tape"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(tapes, func(p string) bool { return filepath.Base(p) == "secops1.tape" }) {
		t.Errorf("docs/media/secops1.tape is missing, so reel 1 is not checked; found %q", tapes)
	}
	m, mErr := loadSecopsManifest()
	for _, path := range tapes {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := resolveSecopsTape(string(data), m, mErr); err != nil {
			t.Errorf("%s: %v", filepath.Base(path), err)
		}
	}
}

// Each fixture must make the resolver fail for its stated reason. A missing
// manifest is not the reason for bad-seat.tape, so that case stays red until
// examples/secops.toml exists.
func TestSecopsTapeCommandsResolveRejectsFixtures(t *testing.T) {
	m, mErr := loadSecopsManifest()
	for _, tc := range []struct{ file, reason string }{
		{"bad-command.tape", "unknown subcommand"},
		{"bad-seat.tape", secopsWant},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "secops", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			err = resolveSecopsTape(string(data), m, mErr)
			if err == nil {
				t.Fatalf("resolver accepted %s, want an error containing %q", tc.file, tc.reason)
			}
			if !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("resolver failed %s with %q, want the reason %q", tc.file, err, tc.reason)
			}
		})
	}
}
