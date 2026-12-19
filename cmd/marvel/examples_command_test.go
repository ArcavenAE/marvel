package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// An example manifest that names a program by a relative path must name one the
// pre-flight finds. marvel work anchors a workspace at the directory of the
// manifest file (workspaceRootFor), and the pre-flight resolves a relative
// command against that anchor, so "bin/simulator" in examples/demo.toml looks
// for examples/bin/simulator and refuses the README Quick Start (marvel#1062).
// The built simulator sits at <repo>/bin/simulator, which the examples reach as
// "../bin/simulator", the form examples/tour.toml already uses. A relative
// script resolves from the same directory, so it reaches <repo>/scripts as
// "../scripts/<name>" and must name a file that exists there.
func TestExampleManifestRelativePathsReachTheirTargets(t *testing.T) {
	repo := t.TempDir()
	wantBin := filepath.Join(repo, "bin", "simulator")
	if err := os.MkdirAll(filepath.Dir(wantBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	paths, err := filepath.Glob(filepath.Join("..", "..", "examples", "*"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no example manifests found: %v", err)
	}
	checked := 0
	for _, src := range paths {
		ext := filepath.Ext(src)
		if ext != ".toml" && ext != ".yaml" {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		m, err := api.ParseManifestBytes(data)
		if err != nil {
			t.Errorf("%s does not parse as a manifest, so its commands and scripts were not checked: %v", filepath.Base(src), err)
			continue
		}
		// Place the manifest where it sits in the repository, one level below
		// the root, and anchor it the way marvel work does.
		placed := filepath.Join(repo, "examples", filepath.Base(src))
		root := workspaceRootFor(placed, m.Workspace.Root)
		for _, tm := range m.Teams {
			for _, r := range tm.Roles {
				if sc := r.Runtime.Script; sc != "" && !filepath.IsAbs(sc) && r.WorkDir == "" && tm.WorkDir == "" {
					checked++
					realRoot := workspaceRootFor(src, m.Workspace.Root)
					if _, err := os.Stat(filepath.Join(realRoot, sc)); err != nil {
						t.Errorf("%s team %s role %s: script %q does not resolve from the manifest's directory: %v", filepath.Base(src), tm.Name, r.Name, sc, err)
					}
				}
				cmd := strings.Fields(r.Runtime.Command)
				if len(cmd) == 0 || filepath.IsAbs(cmd[0]) || !strings.ContainsRune(cmd[0], '/') {
					continue
				}
				if r.WorkDir != "" || tm.WorkDir != "" {
					continue // a declared workdir moves the anchor; these examples declare none
				}
				checked++
				realRoot := workspaceRootFor(src, m.Workspace.Root)
				if msg := relativeCommandProblem(root, realRoot, wantBin, cmd[0]); msg != "" {
					t.Errorf("%s team %s role %s: command %q %s", filepath.Base(src), tm.Name, r.Name, cmd[0], msg)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no example role names a relative program; the test checked nothing")
	}
}

// relativeCommandProblem says why a relative command does not reach a program,
// or "" when it does. root is the anchor where the manifest is placed in the
// scratch repository, and realRoot is its anchor in this repository. The
// command passes when it resolves to wantBin, the built simulator, which is
// not in the tree, or when it names an executable regular file inside this
// repository. A command that resolves to neither, such as "bin/simulator" from
// examples/ (marvel#1062), fails, and so do a directory, a file that is not
// executable and a path that leaves the repository.
func relativeCommandProblem(root, realRoot, wantBin, prog string) string {
	got := filepath.Join(root, prog)
	if got == wantBin {
		return ""
	}
	missing := "resolves to " + got + ", which is neither " + wantBin + " nor a file in the repository"
	repo := repositoryRootAbove(realRoot)
	if repo == "" {
		return "cannot be checked: no go.mod above " + realRoot
	}
	target, err := filepath.EvalSymlinks(filepath.Join(realRoot, prog))
	if err != nil {
		return missing
	}
	if rel, err := filepath.Rel(repo, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "resolves to " + target + ", which is outside the repository " + repo
	}
	info, err := os.Stat(target)
	switch {
	case err != nil:
		return missing
	case !info.Mode().IsRegular():
		return "resolves to " + target + ", which is not a regular file"
	case info.Mode().Perm()&0o111 == 0:
		return "resolves to " + target + ", which is not executable"
	}
	return ""
}

// repositoryRootAbove returns the nearest directory at or above dir that holds
// a go.mod, with symlinks resolved, or "" when there is none.
func repositoryRootAbove(dir string) string {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// The widened check must still refuse a wrong path, not only accept new ones.
// A directory, a file that is not executable, and a path that leaves the
// repository are all refused, even though each exists.
func TestExampleRelativeCommandCheckRejectsWrongPaths(t *testing.T) {
	repo := t.TempDir()
	wantBin := filepath.Join(repo, "bin", "simulator")
	root := filepath.Join(repo, "examples")
	realRoot, err := filepath.Abs(filepath.Join("..", "..", "examples"))
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.sh")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outsideRel, err := filepath.Rel(realRoot, outside)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		prog   string
		reject bool
		why    string
	}{
		{"../bin/simulator", false, "the built simulator, as examples/tour.toml names it"},
		{"../scripts/secops-seat.sh", false, "an executable file in the repository"},
		{"bin/simulator", true, "marvel#1062: resolves to examples/bin/simulator"},
		{"../scripts/no-such-seat.sh", true, "a script that does not exist"},
		{outsideRel, true, "an executable file outside the repository"},
		{"../scripts", true, "a directory"},
		{"../README.md", true, "a file that is not executable"},
	} {
		msg := relativeCommandProblem(root, realRoot, wantBin, tc.prog)
		if tc.reject && msg == "" {
			t.Errorf("command %q (%s) passed the relative-path check, want it refused", tc.prog, tc.why)
		}
		if !tc.reject && msg != "" {
			t.Errorf("command %q (%s) refused by the relative-path check: %s", tc.prog, tc.why, msg)
		}
	}
}
