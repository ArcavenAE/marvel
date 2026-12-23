package api

import (
	"path/filepath"
	"testing"
)

// A role that writes the key with no value is refused, not read as absent.
func TestWritePathsKeyWithNoValue(t *testing.T) {
	t.Parallel()
	_, err := unmarshalManifestYAML([]byte("workspace:\n  name: w\nteams:\n  - name: t\n    roles:\n      - name: r\n        write_paths:\n"))
	if err == nil {
		t.Error("parsed")
	}
}

func TestHandoffFolderAndProtectedNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".git", ".agents", ".codex", ".aws", ".AWS"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			m := r.manifest()
			m.Teams[0].Roles[0].Shift = &ManifestShift{Handoff: r.root + "/" + name + "/{session}/h.md", HandoffMarker: "X"}
			r.refused(m, nil, "is in a protected path")
		})
	}
}

// "~/" in a handoff path is the home marvel itself reads it from.
func TestHandoffTildeIsOneHome(t *testing.T) {
	r := newScopeRig(t)
	t.Setenv("HOME", r.host.MarvelHome)
	m := r.manifest()
	m.Teams[0].Roles[0].Shift = &ManifestShift{Handoff: "~/h/{session}/h.md", HandoffMarker: "X"}
	r.refused(m, nil, "only seats/{session}/")
}

func TestListedGitFolderOddCloneName(t *testing.T) {
	t.Parallel()
	r := newScopeRig(t)
	clone := filepath.Join(r.root, "a[b]")
	git := filepath.Join(clone, ".git")
	r.mkdir(git)
	r.link("/etc/hosts", filepath.Join(git, "next-index-1.lock"))
	m := r.manifest(git)
	m.Teams[0].Roles[0].WorkDir = clone
	r.refused(m, nil, "is a symbolic link")
}

func TestListedGitFolderNestedEntry(t *testing.T) {
	t.Parallel()
	r := newScopeRig(t)
	git := filepath.Join(r.work, ".git")
	r.mkdir(filepath.Join(git, "objects", "fold"))
	r.link("/etc/hosts", filepath.Join(git, "objects", "fold", "l"))
	r.refused(r.manifest(git), nil, "is a symbolic link")
}

func TestHarnessHomeBasesAreNotEntries(t *testing.T) {
	t.Parallel()
	for name, rest := range map[string]string{"the base": "bases/h", "inside it": "bases/h/x", "above it": "bases"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			r.mkdir(filepath.Join(r.root, "bases", "h", "x"))
			r.host.HomeBases = []string{filepath.Join(r.root, "bases", "h")}
			r.refused(r.manifest(filepath.Join(r.root, rest)), nil, "harness home")
		})
	}
}
