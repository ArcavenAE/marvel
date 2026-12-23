//go:build darwin

package api

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"
)

// fGetPath is darwin's F_GETPATH.
const fGetPath = 50

// RealPath is the path the system reports for the opened file: links followed,
// the data volume's long spelling shortened, and letter case and Unicode form
// as stored.
func RealPath(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	var buf [1024]byte // MAXPATHLEN
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), fGetPath, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return "", &os.PathError{Op: "F_GETPATH", Path: path, Err: errno}
	}
	n := bytes.IndexByte(buf[:], 0)
	if n < 0 {
		return "", &os.PathError{Op: "F_GETPATH", Path: path, Err: syscall.ENAMETOOLONG}
	}
	return string(buf[:n]), nil
}
