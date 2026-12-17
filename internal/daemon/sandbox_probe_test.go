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

	"github.com/arcavenae/marvel/internal/session"
)

// Daemon tests that start a session run it under /usr/bin/sandbox-exec, because
// a daemon built by New carries the default privacy deny on darwin. A process
// that is already under a profile can apply another only in some cases.
// Measured (docs/design/seat-tcc-deny.md, section 5, and runs from a seat at
// main): the privacy-deny profile applies from a seat under the same deny, an
// extra deny line is refused, and so is a bare (allow default). Inferred, not
// measured: a seat started before a deny-list change holds the older list, so
// the sessions' profile differs from its own and every pane exits 71. These
// tests cover the probe that lets a test skip in that case, with the reason in
// the output (the same kind of skip internal/session makes in
// run_real_exec_darwin_test.go). The probe applies the profile the sessions
// apply, so a seat on the current profile does not skip. CI runs these tests on
// Linux, where no session is wrapped in sandbox-exec, so the probe has nothing
// to refuse. CI also runs them on macOS, in the restructure-macos job
// (Restructure tests (macOS)), outside any profile: there the probe passes, the
// tests run wrapped, and a skip fails the job, because that job's gate fails on
// a test that skips.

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
	got := sandboxExecRefusal("darwin", anExistingFile(t), probeProfile,
		fakeRun("sandbox-exec: sandbox_apply: Operation not permitted\n", errors.New("exit status 71")))
	if !strings.Contains(got, "sandbox_apply: Operation not permitted") || !strings.Contains(got, "exit status 71") {
		t.Errorf("a refused apply gave reason %q, want the refusal and the exit status in it", got)
	}
}

// probeProfile stands in for the privacy-deny profile the sessions apply.
const probeProfile = "(version 1)\n(allow default)\n(deny file-read* (subpath \"/x\"))\n"

// The probe must apply the profile the sessions apply, not a bare (allow
// default): a bare profile is refused under any outer deny, so every seat
// would skip.
func TestSandboxExecRefusalAppliesTheGivenProfile(t *testing.T) {
	t.Parallel()
	var gotArgs []string
	run := func(_ string, args ...string) ([]byte, error) {
		gotArgs = args
		return nil, nil
	}
	_ = sandboxExecRefusal("darwin", anExistingFile(t), probeProfile, run)
	want := []string{"-p", probeProfile, "/usr/bin/true"}
	if strings.Join(gotArgs, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("the probe ran sandbox-exec with %q, want %q", gotArgs, want)
	}
}

// The skip reason points at a relaunch, since the seat holds a different
// profile from the one the sessions apply.
func TestSandboxSkipReasonNamesADifferentProfileAndARelaunch(t *testing.T) {
	t.Parallel()
	got := sandboxSkipReason(`exit status 71: "sandbox-exec: sandbox_apply: Operation not permitted"`)
	for _, want := range []string{"different profile", "relaunch", "sandbox_apply: Operation not permitted"} {
		if !strings.Contains(got, want) {
			t.Errorf("skip reason %q does not contain %q", got, want)
		}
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
			if got := sandboxExecRefusal(tc.goos, tc.path, probeProfile, tc.run); got != "" {
				t.Errorf("reason = %q, want none", got)
			}
		})
	}
}

// sandboxExecRefusal says why a session cannot start under the sandbox-exec at
// path, or "" when it can, or when no session would be wrapped in it: off darwin
// the privacy deny is not applied, and a missing sandbox-exec is left out of the
// launch. The probe applies profile, the one the sessions apply, so a refusal
// means the caller holds a different profile, not that this one was wrong.
func sandboxExecRefusal(goos, path, profile string, run func(string, ...string) ([]byte, error)) string {
	if goos != "darwin" {
		return ""
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	out, err := run(path, "-p", profile, "/usr/bin/true")
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%v: %q", err, out)
}

// sandboxSkipReason is the text a skipped test prints: what was refused, and
// that a relaunch under the current profile is the way out.
func sandboxSkipReason(refusal string) string {
	return "sandbox-exec refused the privacy-deny profile the sessions apply, so this seat holds a different profile; relaunch it under the current one: " + refusal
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
		profile, err := session.TCCDenyProfile()
		if err != nil {
			return
		}
		sandboxProbeReason = sandboxExecRefusal(runtime.GOOS, "/usr/bin/sandbox-exec", profile,
			func(path string, args ...string) ([]byte, error) {
				return exec.Command(path, args...).CombinedOutput()
			})
	})
	if sandboxProbeReason != "" {
		t.Skip(sandboxSkipReason(sandboxProbeReason))
	}
}
