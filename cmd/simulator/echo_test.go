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

// runSimulator starts the built simulator with args, types the lines into it
// and returns what it printed until done says enough or wait runs out.
func runSimulator(t *testing.T, bin string, typed []string, wait time.Duration, done func(string) bool, args ...string) string {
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
	for _, line := range typed {
		_, _ = io.WriteString(in, line+"\n")
	}

	var out strings.Builder
	deadline := time.After(wait)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return out.String()
			}
			out.WriteString(l + "\n")
			if done(out.String()) {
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

	// A 60 s tick, so in 2 s the start line is all there is on any host.
	quiet := runSimulator(t, bin, []string{"say ready"}, 2*time.Second, func(string) bool { return false }, "--tick", "60000")
	const start = "[agent seat] starting | workspace=default team=default role= tick=60000ms\n"
	if quiet != start {
		t.Errorf("without --echo the output changed:\ngot  %q\nwant %q", quiet, start)
	}

	const first, second = "[agent seat] received: say ready", "[agent seat] received: say again"
	// Both lines are printed, and ticks keep coming after the first one.
	enough := func(out string) bool {
		_, after, ok := strings.Cut(out, first)
		return ok && strings.Contains(out, second) && strings.Contains(after, "context:")
	}
	echoed := runSimulator(t, bin, []string{"say ready", "say again"}, 10*time.Second, enough, "--echo", "--tick", "100")
	for _, want := range []string{first, second} {
		if !strings.Contains(echoed, want) {
			t.Errorf("with --echo the simulator did not print %q; it printed:\n%s", want, echoed)
		}
	}
	if _, after, ok := strings.Cut(echoed, first); !ok || !strings.Contains(after, "context:") {
		t.Errorf("with --echo no tick line follows the received line, so the seat stopped working; it printed:\n%s", echoed)
	}
}
