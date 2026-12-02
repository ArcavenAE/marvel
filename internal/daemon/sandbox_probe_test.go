package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Daemon tests that start a session run it under /usr/bin/sandbox-exec, because
// a daemon built by New carries the default privacy deny on darwin. macOS
// refuses to apply a profile from inside another one, so a seat running under
// the deny cannot run those tests: every pane exits 71 at once. These tests
// cover the probe that lets such a test skip, with its reason in the output,
// where it cannot run (the same skip internal/session makes in
// run_real_exec_darwin_test.go). CI is not inside a profile, so the probe finds
// the program usable there and the tests run.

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

// sandboxExecRefusal is declared here so the tests above compile. It has no body
// yet: it reports no refusal, so no test skips.
func sandboxExecRefusal(_, _ string, _ func(string, ...string) ([]byte, error)) string {
	return ""
}
