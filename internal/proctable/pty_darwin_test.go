//go:build darwin

package proctable

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPty opens a pty pair and returns both ends and the slave's path.
func openPty(t *testing.T) (master, slave *os.File, slavePath string) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	fd := m.Fd()
	if err := unix.IoctlSetInt(int(fd), unix.TIOCPTYGRANT, 0); err != nil {
		t.Fatalf("grant pty: %v", err)
	}
	if err := unix.IoctlSetInt(int(fd), unix.TIOCPTYUNLK, 0); err != nil {
		t.Fatalf("unlock pty: %v", err)
	}
	var name [128]byte
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, fd, unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); e != 0 { //nolint:staticcheck // x/sys has no typed wrapper for TIOCPTYGNAME
		t.Fatalf("name pty: %v", e)
	}
	n := 0
	for n < len(name) && name[n] != 0 {
		n++
	}
	path := string(name[:n])
	s, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return m, s, path
}
