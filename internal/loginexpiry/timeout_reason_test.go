package loginexpiry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// lateExitArg as the first argument makes this test binary the child of
// TestAskCutOffByTheBoundReportsTimedOut: it answers, moves out of the process
// group Ask kills, and exits 0 on its own after the bound has passed. It runs
// from init, ahead of TestMain, which would scrub its environment and add test
// output to its answer.
const lateExitArg = "loginexpiry-late-exit"

func init() {
	if len(os.Args) != 5 || os.Args[1] != lateExitArg {
		return
	}
	marker, leftover := os.Args[2], os.Args[4] == "leftover"
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	wait, err := time.ParseDuration(os.Args[3])
	if err != nil {
		fail(err)
	}
	if leftover {
		// Stays in the group, so the kill at the bound finds a process to hit.
		// Its output goes to /dev/null, so it does not hold the pipe.
		if err := exec.Command("sleep", "60").Start(); err != nil {
			fail(err)
		}
	}
	parent, err := syscall.Getpgid(os.Getppid())
	if err != nil {
		fail(err)
	}
	if err := syscall.Setpgid(0, parent); err != nil {
		fail(err)
	}
	fmt.Print(statusJSON(true, "2026-11-30T05:48:14Z"))
	time.Sleep(wait)
	if err := os.WriteFile(marker, []byte("exited on its own"), 0o600); err != nil {
		fail(err)
	}
	os.Exit(0)
}

// A read the bound cut off says "timed out", even when the child exits 0 on its
// own at that moment. Wait then returns an error that is not ErrWaitDelay: the
// failed group kill in one case, the context's error in the other.
// It must not run in parallel with any test that calls Ask: it changes waitDelay.
func TestAskCutOffByTheBoundReportsTimedOut(t *testing.T) {
	old := waitDelay
	// Long, so the child ends by itself and is not killed after the bound.
	waitDelay = 10 * time.Second
	t.Cleanup(func() { waitDelay = old })
	const bound = 5 * time.Second

	cases := []struct{ name, group string }{
		{"the group kill finds no process", "alone"},
		{"the group kill hits a leftover process", "leftover"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "exited")
			prog := stub(t, fmt.Sprintf(`exec '%s' %s '%s' %s %s`, os.Args[0], lateExitArg, marker, bound+500*time.Millisecond, c.group))

			rd, err := Ask(context.Background(), prog, "", bound)

			// Without this the child was killed at the bound, and the case under
			// test never happened.
			if _, serr := os.Stat(marker); serr != nil {
				t.Fatalf("the child did not exit on its own (err from Ask: %v): %v", err, serr)
			}
			var re *ReadError
			if !errors.As(err, &re) || re.Reason != ReasonTimedOut {
				t.Errorf("reading %+v, err = %v, want a ReadError with reason %q", rd, err, ReasonTimedOut)
			}
		})
	}
}
