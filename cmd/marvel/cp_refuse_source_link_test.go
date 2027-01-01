package main

import (
	"path/filepath"
	"testing"
)

// A listed name counts wherever the walk takes it: a link in the middle of a
// chain, or a part of a link's target, is on the way to the file too. The
// subtest names go into t.TempDir, so none is a listed name.
func TestCpPushJudgesEveryNameOnTheWay(t *testing.T) {
	content := []byte("made-up-contents-4e1\n")
	for label, source := range map[string]func(t *testing.T, dir string) string{
		"file link in the middle": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "store", "abc123"), content)
			cpSymlink(t, filepath.Join(dir, "store", "abc123"), filepath.Join(dir, ".env"))
			cpSymlink(t, filepath.Join(dir, ".env"), filepath.Join(dir, "notes.txt"))
			return filepath.Join(dir, "notes.txt")
		},
		"folder link in the middle": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "store", "abc123"), content)
			cpSymlink(t, filepath.Join(dir, "store"), filepath.Join(dir, "credentials"))
			cpSymlink(t, filepath.Join(dir, "credentials"), filepath.Join(dir, "dl"))
			return filepath.Join(dir, "dl", "abc123")
		},
		"target that leaves a listed folder": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "abc123"), content)
			cpWrite(t, filepath.Join(dir, "credentials", "other"), content)
			cpSymlink(t, "credentials/../abc123", filepath.Join(dir, "notes.txt"))
			return filepath.Join(dir, "notes.txt")
		},
	} {
		t.Run(label, func(t *testing.T) {
			d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
			wantCpSourceRefused(t, d, content, source(t, t.TempDir()), "lab:copy.txt")
		})
	}
}

// The control: a chain of ordinary links to an ordinary file still goes.
func TestCpPushThroughOrdinaryLinksStillGoes(t *testing.T) {
	content := []byte("ordinary text\n")
	dir := t.TempDir()
	cpWrite(t, filepath.Join(dir, "store", "abc123"), content)
	cpSymlink(t, filepath.Join(dir, "store"), filepath.Join(dir, "dl"))
	cpSymlink(t, filepath.Join(dir, "dl", "abc123"), filepath.Join(dir, "notes.txt"))
	d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
	out, err := runCP(filepath.Join(dir, "notes.txt"), "lab:copy.txt")
	if err != nil || !cpCarries(d, content) {
		t.Errorf("err = %v, sent = %v\n%s", err, cpCarries(d, content), out)
	}
}
