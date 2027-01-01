package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wantCpSourceRefused pushes and wants the client's refusal, with no request
// and nothing of the file in the output. The labels go into t.TempDir, so none
// of them is a credential name itself.
func wantCpSourceRefused(t *testing.T, d *cpDaemon, content []byte, args ...string) {
	t.Helper()
	out, err := runCP(args...)
	if err == nil || !strings.Contains(out, "marvel credential") {
		t.Errorf("want a refusal that points at `marvel credential`, err = %v:\n%s", err, out)
	}
	if n := len(d.requests()); n != 0 {
		t.Errorf("the daemon received %d requests, want none", n)
	}
	if strings.Contains(out, cpSum(content)) || strings.Contains(out, strings.TrimSpace(string(content))) {
		t.Errorf("the client's output holds the refused file's digest or contents:\n%s", out)
	}
}

func TestCpPushRefusesEveryWayToASecretSource(t *testing.T) {
	content := []byte("made-up-contents-4e1\n")
	for label, source := range map[string]func(t *testing.T, dir string) string{
		"plain folder": func(t *testing.T, dir string) string {
			file := filepath.Join(dir, "credentials", "deep", "notes.txt")
			cpWrite(t, file, content)
			return file
		},
		"linked folder": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "credentials", "notes.txt"), content)
			cpSymlink(t, filepath.Join(dir, "credentials"), filepath.Join(dir, "dl"))
			return filepath.Join(dir, "dl", "notes.txt")
		},
		"listed link to a plain file": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "notes.txt"), content)
			cpSymlink(t, filepath.Join(dir, "notes.txt"), filepath.Join(dir, "id_ed25519"))
			return filepath.Join(dir, "id_ed25519")
		},
		"relative from inside": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "credentials", "notes.txt"), content)
			t.Chdir(filepath.Join(dir, "credentials"))
			return "notes.txt"
		},
	} {
		t.Run(label, func(t *testing.T) {
			d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
			wantCpSourceRefused(t, d, content, source(t, t.TempDir()), "lab:copy.txt")
		})
	}
	t.Run("replace is no override", func(t *testing.T) {
		d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
		wantCpSourceRefused(t, d, content, cpSource(t, "id_ed25519", content), "lab:copy.txt", "--replace")
	})
	t.Run("no such cluster", func(t *testing.T) {
		d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
		wantCpSourceRefused(t, d, content, cpSource(t, "id_ed25519", content), "nosuch:copy.txt")
	})
}

// The path that is judged is the one the bytes were read through, also when the
// name leads to an ordinary file by the time they have been read.
func TestCpPushRefusesTheWalkedPathNotASecondLook(t *testing.T) {
	content := []byte("made-up-contents-4e1\n")
	root := t.TempDir()
	cpWrite(t, filepath.Join(root, "credentials", "notes.txt"), content)
	cpWrite(t, filepath.Join(root, "plain", "notes.txt"), []byte("ordinary\n"))
	work := filepath.Join(root, "work")
	cpSymlink(t, filepath.Join(root, "credentials"), work)
	was := cpPushStep
	t.Cleanup(func() { cpPushStep = was })
	cpPushStep = func(step string) {
		if step != "resolved" {
			return
		}
		if err := os.Rename(work, filepath.Join(root, "spent")); err != nil {
			t.Error(err)
		}
		cpSymlink(t, filepath.Join(root, "plain"), work)
	}
	d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
	wantCpSourceRefused(t, d, content, filepath.Join(work, "notes.txt"), "lab:copy.txt")
}

// Only the source is judged: a listed remote name on a push still reaches the
// daemon, whose own rule answers, and a pull to a listed local name still goes.
func TestCpOnlyThePushSourceIsJudged(t *testing.T) {
	content := []byte("ordinary text\n")
	t.Run("remote name", func(t *testing.T) {
		d := newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
		if out, err := runCP(cpSource(t, "notes.txt", content), "lab:credentials/copy.txt"); err != nil || !cpCarries(d, content) {
			t.Errorf("err = %v, sent = %v\n%s", err, cpCarries(d, content), out)
		}
	})
	t.Run("pull", func(t *testing.T) {
		d := newCPDaemon(t, cpServes(content, cpSum(content)))
		if out, err := runCP("lab:a.txt", filepath.Join(t.TempDir(), "id_ed25519")); err != nil || len(d.requests()) != 1 {
			t.Errorf("err = %v, %d requests\n%s", err, len(d.requests()), out)
		}
	})
}
