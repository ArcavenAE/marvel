package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cpCarries reports whether any request the daemon saw carries content.
func cpCarries(d *cpDaemon, content []byte) bool {
	want := base64.StdEncoding.EncodeToString(content)
	for _, r := range d.requests() {
		if strings.Contains(string(r.Params), want) {
			return true
		}
	}
	return false
}

// K1 is judged on the file the descriptor read. A parent swapped for a link into
// a K1 directory, swapped back and swapped again leaves every check on a path
// string satisfied, so the K1 bytes must not go out under a clean path. The row
// pins only the moments it swaps at: a check that re-reads a path at another
// moment passes it. What closes the hole is that the file is reached by a walk
// of descriptors (walkSource), and TestCpWalkNamesTheDirectoriesItWalked pins
// that walk's result.
func TestCpPushThatIsSwappedThreeTimesSendsNoK1Bytes(t *testing.T) {
	ordinary, secret := []byte("ordinary text\n"), []byte("a private key\n")
	root := t.TempDir()
	for dir, content := range map[string][]byte{"work": ordinary, "credentials": secret} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "notes.txt"), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	swap := func() {
		for _, step := range []func() error{
			func() error { return os.Rename(filepath.Join(root, "work"), filepath.Join(root, "aside")) },
			func() error { return os.Symlink(filepath.Join(root, "credentials"), filepath.Join(root, "work")) },
		} {
			if err := step(); err != nil {
				t.Fatal(err)
			}
		}
	}
	restore := func() {
		for _, step := range []func() error{
			func() error { return os.Rename(filepath.Join(root, "work"), filepath.Join(root, "spent")) },
			func() error { return os.Rename(filepath.Join(root, "aside"), filepath.Join(root, "work")) },
		} {
			if err := step(); err != nil {
				t.Fatal(err)
			}
		}
	}
	d := newCPDaemon(t, cpPutAnswers(cpSum(ordinary), len(ordinary)))
	was := cpPushStep
	t.Cleanup(func() { cpPushStep = was })
	cpPushStep = func(step string) {
		switch step {
		case "resolved":
			swap()
		case "read":
			restore()
		case "again":
			swap()
		}
	}
	out, _ := runCP(filepath.Join(root, "work", "notes.txt"), "lab:copy.txt")
	if cpCarries(d, secret) {
		t.Errorf("a request carried the bytes of the K1 file after three swaps:\n%s", out)
	}
	if strings.Contains(out, cpSum(secret)) {
		t.Errorf("the client's output holds the digest of the K1 file:\n%s", out)
	}
}

// A directory that can be searched and not read is a legitimate part of a path.
func TestCpPushThroughASearchOnlyParentSendsTheFile(t *testing.T) {
	content := []byte("some notes\n")
	d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
	dir := filepath.Join(t.TempDir(), "gate")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	out, err := runCP(filepath.Join(dir, "notes.txt"), "lab:copy.txt")
	if err != nil || !cpCarries(d, content) {
		t.Errorf("a push through a directory that can only be searched: err = %v, sent = %v\n%s", err, cpCarries(d, content), out)
	}
}

// Relative paths, dot-dot after a link and a link to a directory resolve as the
// file system does, and the digest stays on an ordinary file.
func TestCpPushOfPathsThatNeedAWalkSendsTheFile(t *testing.T) {
	content := []byte("some notes\n")
	root := t.TempDir()
	for _, dir := range []string{"work", "work/sub"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "work", "notes.txt"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "work", "sub"), filepath.Join(root, "dl")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("work/notes.txt", filepath.Join(root, "rel.txt")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	for name, local := range map[string]string{
		"relative":                "work/notes.txt",
		"dot-dot after a link":    root + "/dl/../notes.txt",
		"a relative link":         "rel.txt",
		"dot-dot from a relative": "work/sub/../notes.txt",
	} {
		d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
		out, err := runCP(local, "lab:copy.txt")
		if err != nil || !cpCarries(d, content) || !strings.Contains(out, cpSum(content)) {
			t.Errorf("%s: err = %v, sent = %v\n%s", name, err, cpCarries(d, content), out)
		}
	}
}

// The path K1 judges is the path of the directories the walk held, which is
// what the file system resolves the name to.
func TestCpWalkNamesTheDirectoriesItWalked(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"work", "work/sub", "gate"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"work/notes.txt", "gate/notes.txt"} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"dl":    filepath.Join(root, "work", "sub"),
		"rel":   "work/notes.txt",
		"first": "rel",
		"abs":   filepath.Join(root, "work", "notes.txt"),
		"up":    "work/sub/../notes.txt",
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "gate"), 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "gate"), 0o700) })
	for _, local := range []string{
		root + "/work/notes.txt",
		root + "/dl/../notes.txt",
		root + "/first",
		root + "/abs",
		root + "/up",
		root + "//work/./notes.txt",
		root + "/gate/notes.txt",
		root + "/work/sub/../../work/notes.txt",
	} {
		want, err := filepath.EvalSymlinks(local)
		if err != nil {
			t.Fatalf("%s: %v", local, err)
		}
		f, got, _, err := walkSource(local)
		if err != nil {
			t.Errorf("%s: %v", local, err)
			continue
		}
		_ = f.Close()
		if got != want {
			t.Errorf("%s: the walk names %q, the file system resolves it to %q", local, got, want)
		}
	}
	for name, local := range map[string]string{
		"a link loop":        root + "/loop",
		"a file as a parent": root + "/work/notes.txt/x",
		"a directory":        root + "/work",
	} {
		if name == "a link loop" {
			if err := os.Symlink(root+"/loop", root+"/loop"); err != nil {
				t.Fatal(err)
			}
		}
		if f, _, _, err := walkSource(local); err == nil {
			_ = f.Close()
			t.Errorf("%s: the walk of %s succeeded", name, local)
		}
	}
}
