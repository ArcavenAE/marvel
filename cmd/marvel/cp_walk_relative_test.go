package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A relative source is judged by the whole path it was reached by: the physical
// working directory, the directories it entered and the directories a ".." left.
// Review of marvel#1813, round 6, M2: the names of a relative walk left out the
// working directory, so a file under a K1 directory was judged on a path with no
// K1 component.
func TestCpWalkNamesARelativePathByTheWholePathWalked(t *testing.T) {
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
		"dl":  filepath.Join(root, "work", "sub"),
		"rel": "work/notes.txt",
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ name, cwd, local string }{
		{"a file below the working directory", "", "work/notes.txt"},
		{"a dot-dot out of the working directory", "work/sub", "../notes.txt"},
		{"two dot-dots and back down", "work/sub", "../../work/notes.txt"},
		{"a dot-dot into a sibling", "work", "../gate/notes.txt"},
		{"a dot-dot after a link", "", "dl/../notes.txt"},
		{"a link in the working directory", "", "rel"},
		{"a relative link above the working directory", "work/sub", "../../rel"},
		{"a leading dot", "work", "./notes.txt"},
		{"a working directory reached through a link", "dl", "../notes.txt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Chdir(filepath.Join(root, c.cwd))
			want, err := filepath.EvalSymlinks(root + "/" + c.cwd + "/" + c.local)
			if err != nil {
				t.Fatal(err)
			}
			f, got, _, err := walkSource(c.local)
			if err != nil {
				t.Fatalf("walkSource(%q) from %q: %v", c.local, c.cwd, err)
			}
			_ = f.Close()
			if got != want {
				t.Errorf("walkSource(%q) from %q names %q, the file system resolves it to %q", c.local, c.cwd, got, want)
			}
		})
	}
}

// K4: a file under a K1 directory is refused when it is named relatively, from
// inside the directory or through a ".." out of it, and the same name outside
// one still goes. A scratch HOME holds a fake credentials directory.
func TestCpPushOfARelativeSourceUnderAK1DirectoryPrintsNoDigest(t *testing.T) {
	content := []byte("a refresh token\n")
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	creds := filepath.Join(home, ".config", "gcloud", "legacy_credentials")
	cpWrite(t, filepath.Join(creds, "acct", "adc.json"), content)
	cpWrite(t, filepath.Join(creds, "other", "adc.json"), content)
	cpWrite(t, filepath.Join(home, "work", "adc.json"), content)
	for _, c := range []struct {
		name, cwd, local string
		digest           bool
	}{
		{"from inside the directory", filepath.Join(creds, "acct"), "adc.json", false},
		{"through a dot-dot to a sibling", filepath.Join(creds, "acct"), "../other/adc.json", false},
		{"the same file outside a K1 directory", filepath.Join(home, "work"), "adc.json", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Chdir(c.cwd)
			d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
			// A source under a K1 directory is refused (K4).
			if !c.digest {
				wantCpSourceRefused(t, d, content, c.local, "lab:copy.json")
				return
			}
			out, err := runCP(c.local, "lab:copy.json")
			if err != nil {
				t.Fatalf("push: %v\n%s", err, out)
			}
			if !strings.Contains(out, `"outcome":"written"`) {
				t.Fatalf("no written line:\n%s", out)
			}
			if got := strings.Contains(out, cpSum(content)); got != c.digest {
				t.Errorf("the client's output holds the digest = %v, want %v:\n%s", got, c.digest, out)
			}
		})
	}
}
