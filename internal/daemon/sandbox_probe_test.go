package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// Daemon tests that start a session run it under /usr/bin/sandbox-exec, because
// a daemon built by New carries the default privacy deny on darwin. macOS
// refuses to apply a profile from inside another one, so a seat running under
// the deny cannot run those tests: every pane exits 71 at once. These tests
// cover the probe that lets such a test skip, with its reason in the output,
// where it cannot run (the same skip internal/session makes in
// run_real_exec_darwin_test.go). CI runs these tests on Linux, where no session
// is wrapped in sandbox-exec, so the probe has nothing to refuse. CI also runs
// them on macOS, in the restructure-macos job (Restructure tests (macOS)),
// outside any profile: there the probe passes, the tests run wrapped, and a
// skip fails the job, because that job's gate fails on a test that skips.

// fakeRun stands in for running sandbox-exec, so the probe is tested without it.
func fakeRun(out string, err error) func(string, ...string) ([]byte, error) {
	return func(string, ...string) ([]byte, error) { return []byte(out), err }
}

// anExistingFile is a path that exists, standing in for the sandbox-exec binary.
func anExistingFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sandbox-exec")
	if err := os.WriteFile(p, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSandboxExecRefusalNamesAnApplyRefusal(t *testing.T) {
	t.Parallel()
	got := sandboxExecRefusal("darwin", anExistingFile(t),
		fakeRun("sandbox-exec: sandbox_apply: Operation not permitted\n", errors.New("exit status 71")))
	if !strings.Contains(got, "sandbox_apply: Operation not permitted") || !strings.Contains(got, "exit status 71") {
		t.Errorf("a refused apply gave reason %q, want the refusal and the exit status in it", got)
	}
}

// Controls: each of these leaves the sessions able to run, so the probe says
// nothing and the test is not skipped.
func TestSandboxExecRefusalIsEmptyWhereSessionsCanRun(t *testing.T) {
	t.Parallel()
	refuse := fakeRun("sandbox-exec: sandbox_apply: Operation not permitted\n", errors.New("exit status 71"))
	for _, tc := range []struct {
		name string
		goos string
		path string
		run  func(string, ...string) ([]byte, error)
	}{
		{"the program applies a profile", "darwin", anExistingFile(t), fakeRun("", nil)},
		{"not darwin, where no session is wrapped", "linux", anExistingFile(t), refuse},
		{"no sandbox-exec, where no session is wrapped", "darwin", filepath.Join(t.TempDir(), "absent"), refuse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sandboxExecRefusal(tc.goos, tc.path, tc.run); got != "" {
				t.Errorf("reason = %q, want none", got)
			}
		})
	}
}

// sandboxExecRefusal says why a session cannot start under the sandbox-exec at
// path, or "" when it can, or when no session would be wrapped in it: off darwin
// the privacy deny is not applied, and a missing sandbox-exec is left out of the
// launch. The probe applies the loosest profile there is, so a refusal means the
// caller is already inside a profile, not that the profile was wrong.
func sandboxExecRefusal(goos, path string, run func(string, ...string) ([]byte, error)) string {
	if goos != "darwin" {
		return ""
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	out, err := run(path, "-p", "(version 1)(allow default)", "/usr/bin/true")
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%v: %q", err, out)
}

var (
	sandboxProbeOnce   sync.Once
	sandboxProbeReason string
)

// requireSandboxExec skips the test where a session started by a daemon built
// with New cannot run, and says why in the test output. The probe runs once per
// test binary. It skips nothing off darwin, since no session is wrapped there;
// on a mac outside any profile the probe passes and the tests run wrapped.
func requireSandboxExec(t *testing.T) {
	t.Helper()
	sandboxProbeOnce.Do(func() {
		sandboxProbeReason = sandboxExecRefusal(runtime.GOOS, "/usr/bin/sandbox-exec",
			func(path string, args ...string) ([]byte, error) {
				return exec.Command(path, args...).CombinedOutput()
			})
	})
	if sandboxProbeReason != "" {
		t.Skipf("sandbox-exec cannot start from here (already inside a profile?): %s", sandboxProbeReason)
	}
}
