package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Two more ways the reel driver's guard could still let a call reach what it
// must not (review of marvel#1804, round 4). The guard reads config.yaml as
// text while the marvel client reads it as YAML, and a YAML tag changes what a
// scalar means: "!!binary" base64-decodes a key or a value, so the text of the
// file need not hold the words the guard looks for. And the client resolves a
// relative marvel home to /tmp/marvel.sock, and cannot bind or dial a socket
// path longer than the 104 bytes a unix socket address holds, so a home or a
// socket that is only "inside scratch" on paper can still reach another
// socket. Each test runs a control that passes first.

// A YAML tag on any token of config.yaml is refused. The key
// "Y3VycmVudF9jbHVzdGVy" under !!binary is the bytes of current_cluster, and a
// !!binary value is the bytes of whatever path the encoder chose.
func TestSecopsDriverRefusesAYAMLTagInTheConfig(t *testing.T) {
	inside := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock") }
	outside := func(root string) string { return filepath.Join(root, "real", ".marvel", "run", "marvel.sock") }
	put := func(text string) func(root string) map[string]string {
		return func(root string) map[string]string {
			text = strings.ReplaceAll(text, "OUTSIDE64", base64.StdEncoding.EncodeToString([]byte(outside(root))))
			writeScratchFile(t, filepath.Join(root, "s", "h", ".marvel", "config.yaml"),
				strings.ReplaceAll(strings.ReplaceAll(text, "INSIDE", inside(root)), "OUTSIDE", outside(root)))
			return nil
		}
	}
	t.Run("control: a config with a socket inside scratch and no tag", func(t *testing.T) {
		runDriverGuard(t, put("clusters:\n  - name: scratch\n    socket: INSIDE\n")).passes(t)
	})
	cases := []struct{ name, text string }{
		{"a !!binary key that decodes to current_cluster", "!!binary Y3VycmVudF9jbHVzdGVy: live\nclusters:\n  - name: live\n    socket: INSIDE\n"},
		{"a !!binary socket value that decodes to a path outside scratch", "clusters:\n  - name: live\n    socket: !!binary OUTSIDE64\n"},
		{"a !!binary socket key", "clusters:\n  - name: live\n    !!binary c29ja2V0: OUTSIDE\n"},
		{"a !!str tag on a harmless value", "clusters:\n  - name: !!str scratch\n    socket: INSIDE\n"},
		{"a local tag", "clusters:\n  - name: scratch\n    socket: !local INSIDE\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, put(c.text)).refused(t, "config.yaml")
		})
	}
}

// A marvel home that is not an absolute path is refused: marvel's own path
// resolution falls back to /tmp/marvel.sock for it, so it can dial a socket the
// guard never looked at, whatever the relative path resolves to against the
// working directory.
func TestSecopsDriverRefusesARelativeMarvelHome(t *testing.T) {
	t.Run("control: the same home as an absolute path", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": filepath.Join(root, "s", "h", ".marvel")}
		}).passes(t)
	})
	t.Run("a relative home that resolves inside scratch from the working directory", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": filepath.Join("s", "h", ".marvel")}
		}).refused(t, "MARVEL_HOME")
	})
	t.Run("a home that starts with a dot", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": filepath.Join(".", "s", "h", ".marvel")}
		}).refused(t, "MARVEL_HOME")
	})
}

// A socket path over 104 bytes is refused, whether it is MARVEL_SOCKET or the
// default <home>/run/marvel.sock. The controls sit just under the limit.
func TestSecopsDriverRefusesASocketPathOverTheUnixLimit(t *testing.T) {
	// deepHome returns a marvel home inside scratch whose default socket is n
	// bytes long, and creates it.
	deepHome := func(root string, n int) string {
		const tail = "/.marvel"
		const sock = "/run/marvel.sock"
		base := filepath.Join(root, "s", "deep")
		pad := n - len(base) - len(tail) - len(sock)
		if pad < 1 {
			t.Fatalf("the test root %q is too long to build a %d byte socket path", root, n)
		}
		home := base + strings.Repeat("d", pad) + tail
		if err := os.MkdirAll(filepath.Join(home, "run"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := len(home + sock); got != n {
			t.Fatalf("built a %d byte socket path, wanted %d", got, n)
		}
		return home
	}
	t.Run("control: a default socket of 100 bytes", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": deepHome(root, 100)}
		}).passes(t)
	})
	t.Run("a default socket of 105 bytes", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": deepHome(root, 105)}
		}).refused(t, "marvel.sock")
	})
	// sockOf returns a path inside scratch that is n bytes long.
	sockOf := func(root string, n int) string {
		prefix := filepath.Join(root, "s") + "/"
		if n <= len(prefix) {
			t.Fatalf("the test root %q is too long to build a %d byte socket path", root, n)
		}
		return prefix + strings.Repeat("e", n-len(prefix))
	}
	t.Run("control: MARVEL_SOCKET of 100 bytes inside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_SOCKET": sockOf(root, 100)}
		}).passes(t)
	})
	t.Run("MARVEL_SOCKET of 105 bytes inside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_SOCKET": sockOf(root, 105)}
		}).refused(t, "MARVEL_SOCKET")
	})
}

// marvel cleans MARVEL_HOME as a string (filepath.Clean, so "a/link/../b" is
// "a/b") and then measures and dials the cleaned path, while the guard resolves
// the home with every link followed. A home written with a dot or dot-dot part
// can therefore be inside scratch to the guard and outside it to the client.
// The same holds for the home taken from HOME when MARVEL_HOME is unset.
func TestSecopsDriverRefusesAHomeWhoseCleanedPathLeavesScratch(t *testing.T) {
	// link makes s/link point at s/a/b, and the directories the physical
	// home needs: s/real/.marvel/run is where s/link/../../real leads when the
	// link is followed, and root/real/.marvel/run is where it leads when the
	// string is cleaned first.
	link := func(root string) {
		if err := os.MkdirAll(filepath.Join(root, "s", "a", "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "s", "real", ".marvel", "run"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "s", "a", "b"), filepath.Join(root, "s", "link")); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("control: the home the link spelling reaches physically, written without a dot-dot", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			link(root)
			return map[string]string{"MARVEL_HOME": filepath.Join(root, "s", "real", ".marvel")}
		}).passes(t)
	})
	t.Run("MARVEL_HOME through a link and dot-dot, inside scratch physically and outside lexically", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			link(root)
			return map[string]string{"MARVEL_HOME": root + "/s/link/../../real/.marvel"}
		}).refused(t, "MARVEL_HOME")
	})
	t.Run("the same through HOME, MARVEL_HOME unset", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			link(root)
			return map[string]string{"HOME": root + "/s/link/../../real"}
		}).refused(t, "MARVEL_HOME")
	})
	t.Run("a dot part in an absolute home", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": root + "/s/./h/.marvel"}
		}).refused(t, "MARVEL_HOME")
	})
}

// The length marvel checks is that of the cleaned string, not of the path the
// guard resolves. A long link name that points at a short directory makes a
// default socket path over 104 bytes to marvel, which then falls back to
// /tmp/marvel.sock, while the resolved path is short.
func TestSecopsDriverMeasuresTheSocketPathAsWritten(t *testing.T) {
	longLink := func(root string, n int) string {
		prefix := filepath.Join(root, "s") + "/"
		sock := "/run/marvel.sock"
		if n <= len(prefix)+len(sock) {
			t.Fatalf("the test root %q is too long to build a %d byte socket path", root, n)
		}
		name := prefix + strings.Repeat("l", n-len(prefix)-len(sock))
		if err := os.Symlink(filepath.Join(root, "s", "h", ".marvel"), name); err != nil {
			t.Fatal(err)
		}
		return name
	}
	t.Run("control: a link whose default socket path is 104 bytes", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": longLink(root, 104)}
		}).passes(t)
	})
	t.Run("a link whose default socket path is 105 bytes, pointing at a short directory", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": longLink(root, 105)}
		}).refused(t, "marvel.sock")
	})
	t.Run("control: a MARVEL_SOCKET of 104 bytes", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			prefix := filepath.Join(root, "s") + "/"
			return map[string]string{"MARVEL_SOCKET": prefix + strings.Repeat("e", 104-len(prefix))}
		}).passes(t)
	})
	t.Run("control: a default socket of 104 bytes in a real directory", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			prefix := filepath.Join(root, "s", "d")
			pad := 104 - len(prefix) - len("/.marvel/run/marvel.sock")
			home := prefix + strings.Repeat("d", pad) + "/.marvel"
			if err := os.MkdirAll(filepath.Join(home, "run"), 0o755); err != nil {
				t.Fatal(err)
			}
			return map[string]string{"MARVEL_HOME": home}
		}).passes(t)
	})
}
