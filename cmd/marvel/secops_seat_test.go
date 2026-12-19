package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The seat script (scripts/secops-seat.sh, docs/design/secops-demo-reels.md,
// "The seat script") is what every secops seat runs. These tests run it on
// plain pipes, as a tape's seat would see a line typed into its pane, and
// check the two promises the reels lean on: a line shows once, with its
// prefix, and a replacement seat resumes from the journal.

const secopsTag = "monitoring/triager"

// runSecopsSeat starts the seat script on the given stdin, in a scratch
// SECOPS_DIR, and returns what it printed. The script ends at end of input.
func runSecopsSeat(t *testing.T, dir, stdin string) (string, error) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "secops-seat.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, secopsTag)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"SECOPS_DIR=" + dir,
		"SECOPS_LOG=" + filepath.Join(dir, "handoff.log"),
	}
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return out.String(), err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(10 * time.Second):
		if err := cmd.Process.Kill(); err != nil {
			t.Errorf("the seat script outlived its deadline and could not be killed: %v", err)
		}
		t.Logf("seat script ended after the kill: %v", <-done)
		return out.String(), os.ErrDeadlineExceeded
	}
}

func TestSecopsSeatPrintsOnce(t *testing.T) {
	dir := t.TempDir()
	out, err := runSecopsSeat(t, dir, "alert dock-7 beacon lost\n")
	want := "[" + secopsTag + "] alert dock-7 beacon lost"
	if got := strings.Count(out, "alert dock-7 beacon lost"); got != 1 {
		t.Errorf("an injected line shows %d times, want once; seat output (err %v): %q", got, err, out)
	}
	if !strings.Contains(out, want+"\n") {
		t.Errorf("the line does not show with its prefix %q; seat output (err %v): %q", "["+secopsTag+"] ", err, out)
	}
	if !strings.Contains(out, "["+secopsTag+"] ready\n") {
		t.Errorf("the seat does not print its ready line; seat output (err %v): %q", err, out)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "handoff.log"))
	if got := strings.Count(string(log), "alert dock-7 beacon lost"); got != 1 {
		t.Errorf("SECOPS_LOG holds the line %d times, want once: %q", got, log)
	}
}

func TestSecopsSeatResumes(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "journal", filepath.FromSlash(secopsTag))
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("first line\nINC-0042 opened\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runSecopsSeat(t, dir, "")
	want := "[" + secopsTag + "] resuming: INC-0042 opened\n"
	if !strings.Contains(out, want) {
		t.Errorf("a seat started over a journal does not print %q; seat output (err %v): %q", want, err, out)
	}
	if strings.Contains(out, "resuming: first line") {
		t.Errorf("the seat resumed from an earlier journal line, not the last: %q", out)
	}
}

func TestSecopsSeatStartsFreshWithoutJournal(t *testing.T) {
	out, err := runSecopsSeat(t, t.TempDir(), "")
	if strings.Contains(out, "resuming") {
		t.Errorf("a seat with no journal printed a resuming line: %q", out)
	}
	if !strings.Contains(out, "["+secopsTag+"] ready\n") {
		t.Errorf("a fresh seat does not print its ready line; seat output (err %v): %q", err, out)
	}
}
