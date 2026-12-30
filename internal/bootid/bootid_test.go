package bootid

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const rawID = "1F2E3D4C-5B6A-4978-8695-A4B3C2D1E0F9"

func sources(goos, value string, err error) Sources {
	return Sources{
		OS:       goos,
		Sysctl:   func(string) (string, error) { return value, err },
		ReadFile: func(string) ([]byte, error) { return []byte(value + "\n"), err },
	}
}

// The same boot gives the same value, the value is not the raw id, and a read
// that gives nothing usable gives no value.
func TestBootIDIsHashedAndNeverEmpty(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		first := Hash(sources(goos, rawID, nil))
		if len(first) != 32 {
			t.Errorf("%s: Hash = %q, want 32 hex digits", goos, first)
		}
		if again := Hash(sources(goos, rawID, nil)); again != first {
			t.Errorf("%s: a second read = %q, want %q", goos, again, first)
		}
		if strings.Contains(strings.ToLower(first), strings.ToLower(rawID[:8])) {
			t.Errorf("%s: the value holds the raw id", goos)
		}
		if other := Hash(sources(goos, "0"+rawID[1:], nil)); other == first {
			t.Errorf("%s: another boot gave the same value", goos)
		}
		for name, s := range map[string]Sources{
			"empty":    sources(goos, "", nil),
			"all zero": sources(goos, "00000000-0000-0000-0000-000000000000", nil),
			"failed":   sources(goos, rawID, errors.New("no")),
		} {
			if got := Hash(s); got != "" {
				t.Errorf("%s: %s read: Hash = %q, want none", goos, name, got)
			}
		}
	}
	if got := Hash(sources("plan9", rawID, nil)); got != "" {
		t.Errorf("an OS with no boot source: Hash = %q, want none", got)
	}
}

// Each OS has one source, and no other is ever read, so two daemons on one
// computer cannot disagree and kern.uuid cannot come back.
func TestBootIDReadsOnlyTheBootSource(t *testing.T) {
	for _, tt := range []struct{ goos, want string }{
		{"darwin", "sysctl kern.bootsessionuuid"},
		{"linux", "file /proc/sys/kernel/random/boot_id"},
	} {
		for _, fail := range []bool{false, true} {
			var reads []string
			note := func(kind, name string) (string, error) {
				reads = append(reads, kind+" "+name)
				if fail || kind+" "+name != tt.want {
					return "", fmt.Errorf("not the boot source")
				}
				return rawID, nil
			}
			got := Hash(Sources{
				OS:     tt.goos,
				Sysctl: func(n string) (string, error) { return note("sysctl", n) },
				ReadFile: func(n string) ([]byte, error) {
					v, err := note("file", n)
					return []byte(v), err
				},
			})
			if len(reads) != 1 || reads[0] != tt.want {
				t.Errorf("%s (failing %v): reads = %v, want only %q", tt.goos, fail, reads, tt.want)
			}
			if (got == "") != fail {
				t.Errorf("%s (failing %v): Hash = %q", tt.goos, fail, got)
			}
		}
	}
}
