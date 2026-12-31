// Package bootid names the running boot of this computer for grouping the
// vitals of daemons that share a kernel (docs/design/host-name-display.md
// section 3.1). The boot id is random and new at each boot: it is not a
// permanent id of the computer, so nothing may store it or compare it with an
// earlier one. Only its hash leaves this package.
package bootid

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"runtime"
	"strings"
)

// label is the fixed message the boot id keys, so marvel's value does not
// match the raw id in other files.
const label = "marvel host boot id v1"

// Sources are the reads Hash may make, so a test can stand in for the kernel.
type Sources struct {
	OS       string
	Sysctl   func(name string) (string, error)
	ReadFile func(path string) ([]byte, error)
}

// Host is the running host's sources.
func Host() Sources {
	return Sources{OS: runtime.GOOS, Sysctl: sysctl, ReadFile: os.ReadFile}
}

// Hash is the HMAC-SHA256 of the label keyed by the boot id, cut to 16 bytes
// and written as hex. It is "" when the read failed or gave an empty or
// all-zero id, and on an OS with no boot source. No source falls back to
// another: two daemons on one computer could then disagree.
func Hash(s Sources) string {
	var raw string
	var err error
	switch s.OS {
	case "darwin":
		raw, err = s.Sysctl("kern.bootsessionuuid")
	case "linux":
		var b []byte
		b, err = s.ReadFile("/proc/sys/kernel/random/boot_id")
		raw = string(b)
	default:
		return ""
	}
	raw = strings.TrimSpace(raw)
	if err != nil || strings.Trim(raw, "0-\x00") == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(raw))
	mac.Write([]byte(label))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}
