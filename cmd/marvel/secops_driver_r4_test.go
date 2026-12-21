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
