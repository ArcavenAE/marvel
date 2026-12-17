package daemon

import (
	"os"
	"syscall"
	"testing"
)

// writeExecutable writes a fake tmux (or any script the test will exec) and
// fails the test if it cannot. The daemon tests that write a script and then
// exec it go through here, as the tmux package tests do (marvel#1554).
//
// The write holds syscall.ForkLock for reading, as the syscall package asks of
// code that opens a descriptor. Go's fork takes the lock for writing, so no
// child is forked while the script is open for writing. Without it, a child
// that a parallel test forks in that window inherits the write descriptor
// until it execs, and exec of the script fails with "text file busy".
func writeExecutable(t *testing.T, path string, body []byte) {
	t.Helper()
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, body, 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
}
