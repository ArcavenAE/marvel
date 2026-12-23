package main

import (
	"bufio"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runSimulator starts the built simulator with args, types line into it and
// returns what it printed in the wait that follows. It stops early once a
// received line shows.
func runSimulator(t *testing.T, bin, line string, wait time.Duration, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"--name", "seat"}, args...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		s := bufio.NewScanner(r)
		for s.Scan() {
			lines <- s.Text()
		}
	}()
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = w.Close()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		for range lines {
		}
	})
	// A simulator that refused its flags has already closed its input.
	_, _ = io.WriteString(in, line+"\n")

	var out strings.Builder
	deadline := time.After(wait)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return out.String()
			}
			out.WriteString(l + "\n")
			if strings.Contains(l, "received: ") {
				return out.String()
			}
		case <-deadline:
			return out.String()
		}
	}
}

// The mixed-team tape types a task into each simulated seat, so the simulator
// can print what it was given. It does so only when asked: the other tapes say
// it does not read its input.
func TestSimulatorPrintsAReceivedLineOnlyWithTheEchoFlag(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "marvel-simulator")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build the simulator: %v\n%s", err, out)
	}
	quiet := runSimulator(t, bin, "say ready", 2*time.Second)
	if strings.Contains(quiet, "received:") {
		t.Errorf("without --echo the simulator printed what it was sent:\n%s", quiet)
	}
	echoed := runSimulator(t, bin, "say ready", 10*time.Second, "--echo")
	if want := "[agent seat] received: say ready"; !strings.Contains(echoed, want) {
		t.Errorf("with --echo the simulator did not print %q; it printed:\n%s", want, echoed)
	}
}
