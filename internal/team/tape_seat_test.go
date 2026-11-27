package team

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The M1 tape's stand-in seat is asked for its handoff with the notice marvel
// types into a pane, and what it writes is read by the check that starts the
// shift (aae-orc-90kp4).
func TestTapeSeatWritesAHandoffMarvelAccepts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const marker = "TAPE-MARK-7"
	sess := api.Session{Name: "crew-worker-g1-0", Workspace: "demo"}
	prep := prepareHandoffNotice(pressureNotice, "~/handoffs/{session}.md", marker, 2*time.Minute, false, sess)
	if prep.heldDir != nil {
		t.Cleanup(func() { _ = prep.heldDir.Close() })
	}
	if prep.path == "" {
		t.Fatalf("setup: the notice names no path: %q", prep.text)
	}

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "marvel"), []byte("#!/bin/sh\ncat >/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "/bin/bash", "../../scripts/tape-seat.sh",
		"--window", "200000", "--interval", "1", "--lifetime", "20")
	cmd.Env = []string{
		"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin",
		"MARVEL_SESSION=" + sess.Name, "MARVEL_WORKSPACE=" + sess.Workspace,
		"MARVEL_HANDOFF_PATH=" + prep.path,
	}
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	if _, err := io.WriteString(stdin, "carry on with the tests\n"); err != nil {
		t.Fatalf("the seat is not reading its input: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(prep.path); err == nil {
		t.Fatal("the seat wrote a handoff before it was asked for one")
	}
	if _, err := io.WriteString(stdin, prep.text+"\n"); err != nil {
		t.Fatalf("the seat stopped reading before the notice arrived: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !handoffComplete(prep.path, marker) {
		if time.Now().After(deadline) {
			t.Fatalf("10 seconds after the notice, %s is not a handoff marvel accepts (content, then the marker %q)", prep.path, marker)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
