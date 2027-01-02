package session

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A program, or a folder above it, that another user owns is not run. A test
// cannot give a file away, so it stands in for the owner of one path.
func TestPreflightAnotherUsersProgramOrFolderIsNotRun(t *testing.T) {
	for name, theirs := range map[string]func(f *preFixture, path string) bool{
		"the program": func(_ *preFixture, path string) bool { return filepath.Base(path) == "check" },
		"its folder": func(f *preFixture, path string) bool {
			return filepath.Base(path) == filepath.Base(filepath.Dir(f.stub)) && path != f.stub
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, "exit 0", loadedStartLimit)
			was := preflightOwner
			t.Cleanup(func() { preflightOwner = was })
			preflightOwner = func(path string, fi fs.FileInfo) (int, bool) {
				if theirs(f, path) {
					return os.Getuid() + 1, true
				}
				return was(path, fi)
			}
			wantRefused(t, tried(t, f.mgr), "owned by neither root nor marvel's user")
			f.notRun(t)
		})
	}
}

// What a check leaves behind is killed after the check exits and before it is
// reaped, while its group number is still its own.
func TestPreflightKillsTheGroupBeforeTheReap(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	writeStub(t, f.stub, f.out, fmt.Sprintf("/bin/sleep 30 &\necho $! > '%s/child'\nexit 0", f.out))
	var unreaped, childAlive bool
	was := preflightBeforeReap
	t.Cleanup(func() { preflightBeforeReap = was })
	preflightBeforeReap = func(leader int) {
		// The leader has exited. Signal 0 still finds it until it is reaped.
		unreaped = syscall.Kill(leader, 0) == nil
		childAlive = syscall.Kill(f.childPID(t), 0) == nil
	}
	mustStart(t, tried(t, f.mgr))
	if !unreaped {
		t.Error("the leader was reaped before the last kill")
	}
	if !childAlive {
		t.Error("the program the check left was gone before the last kill")
	}
	wantGone(t, f.childPID(t))
}

// An address that does not parse as a URL with its userinfo apart is left out,
// so a password never reaches a check in the bus setting.
func TestPreflightBusAddressesCarryNoUserinfo(t *testing.T) {
	for in, want := range map[string]string{
		"nats://127.0.0.1:4222":                   "nats://127.0.0.1:4222",
		"nats://u:pw-9d@127.0.0.1:4222":           "nats://127.0.0.1:4222",
		"u:pw-9d@127.0.0.1:4222":                  "",
		"u:pw-9d@h:1, nats://u:pw-9d@127.0.0.1:2": "nats://127.0.0.1:2",
	} {
		if got := withoutUserinfo(in); got != want {
			t.Errorf("withoutUserinfo(%q) = %q, want %q", in, got, want)
		}
	}
}
