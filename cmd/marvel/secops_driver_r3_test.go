package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Three more ways the reel driver's guard could still let a call reach what it
// must not (review of marvel#1804, round 3). The guard reads config.yaml as
// text while the marvel client reads it as YAML, so a spelling the text check
// does not know can still name a cluster; the default socket the client dials
// when MARVEL_SOCKET is unset sits under <home>/run, which can be a link; and
// the fallback teardown's own marvel call is the one call not yet bounded.
// Each test runs a control that passes first, so a refusal is the driver's own.

// A config.yaml that names a current cluster in any spelling, that holds any
// path outside the scratch directory under any key, whose socket value sits on
// the next line, or that cannot be read, is refused before any marvel call. The
// client dials what such a file names whenever MARVEL_SOCKET is unset.
func TestSecopsDriverRefusesAConfigItCannotShowIsHarmless(t *testing.T) {
	inside := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock") }
	outside := func(root string) string { return filepath.Join(root, "real", ".marvel", "run", "marvel.sock") }
	cfgPath := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "config.yaml") }
	put := func(text string) func(root string) map[string]string {
		return func(root string) map[string]string {
			writeScratchFile(t, cfgPath(root), strings.ReplaceAll(strings.ReplaceAll(text, "INSIDE", inside(root)), "OUTSIDE", outside(root)))
			return nil
		}
	}

	t.Run("control: a config with a path inside scratch under another key", func(t *testing.T) {
		runDriverGuard(t, put("clusters:\n  - name: scratch\n    address: INSIDE\n")).passes(t)
	})
	t.Run("control: a config with a socket inside scratch on the next line", func(t *testing.T) {
		runDriverGuard(t, put("clusters:\n  - name: scratch\n    socket:\n      INSIDE\n")).passes(t)
	})
	cases := []struct{ name, text string }{
		{"a double-quoted current_cluster key", "\"current_cluster\": live\nclusters:\n  - name: live\n    socket: INSIDE\n"},
		{"a single-quoted current_cluster key", "'current_cluster': live\nclusters:\n  - name: live\n    socket: INSIDE\n"},
		{"a current_cluster value on the next line", "current_cluster:\n  live\nclusters:\n  - name: live\n    socket: INSIDE\n"},
		{"a current_cluster key with an empty value", "current_cluster: \"\"\nclusters: []\n"},
		{"a socket value outside scratch on the next line", "clusters:\n  - name: live\n    socket:\n      OUTSIDE\n"},
		{"a path outside scratch under a key the guard does not know", "clusters:\n  - name: live\n    address: OUTSIDE\n"},
		{"a quoted socket key with a value outside scratch", "clusters:\n  - name: live\n    \"socket\": OUTSIDE\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, put(c.text)).refused(t, "config.yaml")
		})
	}
	t.Run("a config.yaml that cannot be read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("a file mode does not stop root from reading")
		}
		g := runDriverGuard(t, func(root string) map[string]string {
			writeScratchFile(t, cfgPath(root), "clusters: []\n")
			if err := os.Chmod(cfgPath(root), 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(cfgPath(root), 0o644) })
			return nil
		})
		g.refused(t, "config.yaml")
	})
	t.Run("a config.yaml that is a link to nothing", func(t *testing.T) {
		g := runDriverGuard(t, func(root string) map[string]string {
			if err := os.Symlink(filepath.Join(root, "real", "missing.yaml"), cfgPath(root)); err != nil {
				t.Fatal(err)
			}
			return nil
		})
		g.refused(t, "config.yaml")
	})
}

// With MARVEL_SOCKET unset and no cluster in the config, the client dials
// <home>/run/marvel.sock. The home can be inside scratch while its run
// directory is a link that leaves it, so the guard must resolve that default
// socket path, following every link, and refuse when it is not inside scratch.
func TestSecopsDriverRefusesADefaultSocketThatLeavesScratch(t *testing.T) {
	altHome := func(root string) string { return filepath.Join(root, "s", "alt", ".marvel") }
	linkRun := func(root, target string) map[string]string {
		if err := os.MkdirAll(altHome(root), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(altHome(root), "run")); err != nil {
			t.Fatal(err)
		}
		return map[string]string{"MARVEL_HOME": altHome(root)}
	}
	t.Run("control: run is a link to a directory inside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return linkRun(root, filepath.Join(root, "s", "rundir"))
		}).passes(t)
	})
	t.Run("run is a link to a directory outside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return linkRun(root, filepath.Join(root, "real", ".marvel", "run"))
		}).refused(t, "marvel.sock")
	})
	t.Run("run is a link to a link that leaves scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			hop := filepath.Join(root, "s", "hop")
			if err := os.Symlink(filepath.Join(root, "real", ".marvel", "run"), hop); err != nil {
				t.Fatal(err)
			}
			return linkRun(root, hop)
		}).refused(t, "marvel.sock")
	})
}

// The fallback teardown the driver defines runs `marvel stop --teardown`. Like
// every other marvel call the driver makes, it must not be able to hold the
// driver: a stop that never returns is ended by the driver's own bound, and the
// recorded daemon pid is then ended by the pid.
func TestSecopsDriverBoundsTheFallbackTeardownStop(t *testing.T) {
	const bound = 25 * time.Second
	daemon := exec.Command("sleep", "60")
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { _ = daemon.Wait(); close(gone) }()
	t.Cleanup(func() { _ = daemon.Process.Kill() })

	began := time.Now()
	g := runDriverWith(t, "1", 40*time.Second, func(root string) map[string]string {
		procRoot := filepath.Join(root, "proc")
		fakeProc(t, procRoot, daemon.Process.Pid, "4242")
		return map[string]string{
			"SECOPS_PROC_ROOT":   procRoot,
			"TAPE_DAEMON_PID":    strconv.Itoa(daemon.Process.Pid),
			"TAPE_TEARDOWN_WAIT": "1",
			"FAIL":               "inject",
			"HANG":               "stop",
		}
	})
	took := time.Since(began)
	if g.timedOut {
		t.Fatalf("stop-bound: the driver must end by itself when the teardown's stop never returns, within %s, and it was still running after %s; output:\n%s", bound, took.Round(time.Second), g.out)
	}
	if g.status != 1 {
		t.Errorf("stop-bound-status: the driver must exit 1 after a failed inject, and it exited %d; output:\n%s", g.status, g.out)
	}
	if took > bound {
		t.Errorf("stop-bound-time: the driver must end within %s with a stop that never returns, and it took %s", bound, took.Round(time.Second))
	}
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Errorf("stop-bound-daemon: after the bounded stop the driver must end the recorded daemon pid, and it still runs; output:\n%s", g.out)
	}
}

// Round 3, second red (Red Gate on 689d6a17). The marvel client reads config.yaml
// as YAML, so a spelling the guard's text check cannot decode must be refused, a
// path outside scratch must be refused under any key and in any list or relative
// form, and the default socket must be checked as the file the client dials, not
// only the directory above it.
func TestSecopsDriverRefusesWhatTheTextCheckCannotDecode(t *testing.T) {
	inside := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock") }
	outside := func(root string) string { return filepath.Join(root, "real", ".marvel", "run", "marvel.sock") }
	put := func(text string) func(root string) map[string]string {
		return func(root string) map[string]string {
			writeScratchFile(t, filepath.Join(root, "s", "h", ".marvel", "config.yaml"), strings.ReplaceAll(strings.ReplaceAll(text, "INSIDE", inside(root)), "OUTSIDE", outside(root)))
			return nil
		}
	}
	t.Run("control: a path inside scratch in a flow list under an unrelated key", func(t *testing.T) {
		runDriverGuard(t, put("clusters: []\njournal: INSIDE\npaths: [INSIDE]\n")).passes(t)
	})
	t.Run("control: a relative socket that stays inside scratch", func(t *testing.T) {
		runDriverGuard(t, put("clusters:\n  - name: scratch\n    socket: s/h/.marvel/run/marvel.sock\n")).passes(t)
	})
	cases := []struct{ name, text string }{
		// YAML decodes \x5f in a double-quoted key to an underscore.
		{"a double-quoted current_cluster key spelled with an escape", "\"current\\x5fcluster\": live\nclusters:\n  - name: live\n    socket: INSIDE\n"},
		// A relative value is dialed as written, against the working directory.
		{"a relative socket that leads out of scratch", "clusters:\n  - name: live\n    socket: real/.marvel/run/marvel.sock\n"},
		// A green that only adds one more key to its list still passes these.
		{"an outside path under a second unknown key", "clusters: []\njournal: OUTSIDE\n"},
		{"an outside path in a flow list under an unknown key", "clusters: []\npaths: [OUTSIDE]\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, put(c.text)).refused(t, "config.yaml")
		})
	}
}

// With a run directory that is real and inside scratch, the client still dials
// <home>/run/marvel.sock as the file it is, and that name can be a link that
// leaves scratch. A guard that resolves only the directory misses it.
func TestSecopsDriverRefusesADefaultSocketThatIsALinkOutOfScratch(t *testing.T) {
	altHome := func(root string) string { return filepath.Join(root, "s", "alt", ".marvel") }
	setup := func(root, target string) map[string]string {
		if err := os.MkdirAll(filepath.Join(altHome(root), "run"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeScratchFile(t, target, "")
		if err := os.Symlink(target, filepath.Join(altHome(root), "run", "marvel.sock")); err != nil {
			t.Fatal(err)
		}
		return map[string]string{"MARVEL_HOME": altHome(root)}
	}
	t.Run("control: marvel.sock is a link to a file inside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return setup(root, filepath.Join(root, "s", "sock-target"))
		}).passes(t)
	})
	t.Run("marvel.sock is a link to a file outside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return setup(root, filepath.Join(root, "real", ".marvel", "run", "marvel.sock"))
		}).refused(t, "marvel.sock")
	})
}

// A socket key can be written so that the colon is a token of its own: with a
// quoted key, with a space before the colon, or as an explicit key. The client
// reads each as the key socket and dials the value as written, from the
// driver's working directory, so a bare name that resolves outside scratch must
// be refused whatever the key's spelling (Red Gate on 3c16c54f).
func TestSecopsDriverRefusesABareSocketNameWhateverTheKeySpelling(t *testing.T) {
	inside := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock") }
	put := func(text string) func(root string) map[string]string {
		return func(root string) map[string]string {
			writeScratchFile(t, filepath.Join(root, "s", "h", ".marvel", "config.yaml"), strings.ReplaceAll(text, "INSIDE", inside(root)))
			return nil
		}
	}
	spellings := []struct{ name, key string }{
		{"a quoted key", "\"socket\":"},
		{"a space before the colon", "socket :"},
		{"an explicit key", "? socket\n    :"},
	}
	for _, k := range spellings {
		t.Run("control: "+k.name+" with a socket inside scratch", func(t *testing.T) {
			runDriverGuard(t, put("clusters:\n  - name: scratch\n    "+k.key+" INSIDE\n")).passes(t)
		})
		t.Run(k.name+" with a bare name that resolves outside scratch", func(t *testing.T) {
			runDriverGuard(t, put("clusters:\n  - name: live\n    "+k.key+" marvel.sock\n")).refused(t, "config.yaml")
		})
	}
}

// Two more forms that hide a bare socket name from a check that reads tokens
// (Red Gate on b479ab24). A comment can sit between the key and a value on the
// next line, and an alias can stand for the key, so the name after either is
// not the token after the text socket:. The guard must refuse a config.yaml
// that holds a comment mark, an anchor or an alias, since it cannot tell what
// they stand for.
func TestSecopsDriverRefusesACommentOrAliasBetweenASocketKeyAndItsValue(t *testing.T) {
	inside := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock") }
	put := func(text string) func(root string) map[string]string {
		return func(root string) map[string]string {
			writeScratchFile(t, filepath.Join(root, "s", "h", ".marvel", "config.yaml"), strings.ReplaceAll(text, "INSIDE", inside(root)))
			return nil
		}
	}
	cases := []struct{ name, text string }{
		{"a comment between the key and a bare name on the next line", "clusters:\n  - name: live\n    socket: # note\n      marvel.sock\n"},
		{"a comment between a spaced key and a bare name on the next line", "clusters:\n  - name: live\n    socket : # note\n      marvel.sock\n"},
		{"an alias that stands for the socket key", "clusters:\n  - name: &k socket\n    *k : marvel.sock\n"},
		{"an alias that stands for the socket key, with another key between", "clusters:\n  - name: &k socket\n    other: x\n    *k : marvel.sock\n"},
		{"an anchor on a socket value inside scratch", "clusters:\n  - name: scratch\n    socket: &s INSIDE\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, put(c.text)).refused(t, "config.yaml")
		})
	}
}
