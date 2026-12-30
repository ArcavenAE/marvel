package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/shorttmp"
)

// Four ways the reel driver could still reach what it must not, or hang on
// what it calls (review of marvel#1804). Each test runs the driver against the
// stand-in marvel of runDriverWith, with a control that passes first, so a
// refusal or a bounded exit is the driver's own and not a script that does
// nothing.

const reelThreeResume = "[incident-response/commander] resuming: INC-0042 opened, owner commander"

func writeScratchFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// With MARVEL_SOCKET unset the marvel client reads config.yaml in the home, and
// its current_cluster entry can name any socket or server. The driver must
// refuse, before any marvel call, when that file names a current cluster or a
// socket or server outside the scratch directory.
func TestSecopsDriverRefusesAConfigThatNamesAnotherCluster(t *testing.T) {
	inside := func(root string) string { return filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock") }
	outside := func(root string) string { return filepath.Join(root, "real", ".marvel", "run", "marvel.sock") }
	configOf := func(home func(string) string, text string) func(root string) map[string]string {
		return func(root string) map[string]string {
			writeScratchFile(t, filepath.Join(home(root), "config.yaml"), strings.ReplaceAll(strings.ReplaceAll(text, "INSIDE", inside(root)), "OUTSIDE", outside(root)))
			if strings.Contains(home(root), "alt") {
				return map[string]string{"MARVEL_HOME": home(root)}
			}
			return nil
		}
	}
	defaultHome := func(root string) string { return filepath.Join(root, "s", "h", ".marvel") }
	altHome := func(root string) string { return filepath.Join(root, "s", "alt", ".marvel") }

	t.Run("control: a config with no current cluster and a socket inside scratch", func(t *testing.T) {
		runDriverGuard(t, configOf(defaultHome, "clusters:\n  - name: scratch\n    socket: INSIDE\n")).passes(t)
	})
	t.Run("control: a config with no clusters", func(t *testing.T) {
		runDriverGuard(t, configOf(defaultHome, "clusters: []\n")).passes(t)
	})
	cases := []struct {
		name string
		home func(root string) string
		text string
	}{
		{"a current cluster whose socket is inside scratch", defaultHome, "current_cluster: scratch\nclusters:\n  - name: scratch\n    socket: INSIDE\n"},
		{"a current cluster that names no socket", defaultHome, "current_cluster: local\nclusters:\n  - name: local\n"},
		{"no current cluster, and a cluster socket outside scratch", defaultHome, "clusters:\n  - name: live\n    socket: OUTSIDE\n"},
		{"no current cluster, and a cluster server on another host", defaultHome, "clusters:\n  - name: far\n    server: mrvl://someone@host.example:2222\n"},
		{"a current cluster in a marvel home named by MARVEL_HOME", altHome, "current_cluster: live\nclusters:\n  - name: live\n    socket: OUTSIDE\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, configOf(c.home, c.text)).refused(t, "config.yaml")
		})
	}
}

// secops_resolve follows at most 20 links and then reports the last link as the
// path. A chain longer than that, or a loop, ends at a link inside scratch that
// leads out, so the guard must refuse a path it cannot fully resolve.
func TestSecopsDriverRefusesALinkChainItCannotFollow(t *testing.T) {
	chain := func(root string, n int, target string) string {
		dir := filepath.Join(root, "s", "chain")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		prev := target
		for i := 0; i < n; i++ {
			link := filepath.Join(dir, "l"+strconv.Itoa(i))
			if err := os.Symlink(prev, link); err != nil {
				t.Fatal(err)
			}
			prev = link
		}
		return prev
	}
	t.Run("control: a chain of 3 links that ends inside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			target := filepath.Join(root, "s", "h", "sock-target")
			writeScratchFile(t, target, "")
			return map[string]string{"MARVEL_SOCKET": chain(root, 3, target)}
		}).passes(t)
	})
	t.Run("a chain of 25 links that ends outside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			target := filepath.Join(root, "real", "sock-target")
			writeScratchFile(t, target, "")
			return map[string]string{"MARVEL_SOCKET": chain(root, 25, target)}
		}).refused(t, "MARVEL_SOCKET")
	})
	t.Run("a marvel home that is a chain of 25 links ending outside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			target := filepath.Join(root, "real", "home-target")
			writeScratchFile(t, target, "")
			return map[string]string{"MARVEL_HOME": chain(root, 25, target)}
		}).refused(t, "MARVEL_HOME")
	})
	t.Run("a loop of links", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			dir := filepath.Join(root, "s", "loop")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "b"), filepath.Join(dir, "a")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err != nil {
				t.Fatal(err)
			}
			return map[string]string{"MARVEL_SOCKET": filepath.Join(dir, "a")}
		}).refused(t, "MARVEL_SOCKET")
	})
}

// fakeProc writes a /proc-shaped entry for pid whose start field is token, in
// the layout secops_proc_start reads (field 22 of stat).
func fakeProc(t *testing.T, procRoot string, pid int, token string) string {
	t.Helper()
	path := filepath.Join(procRoot, strconv.Itoa(pid), "stat")
	writeScratchFile(t, path, fmt.Sprintf("%d (sleep) S %s%s\n", pid, strings.Repeat("0 ", 18), token))
	return path
}

// The fallback teardown the driver defines when the tape's own is not in scope
// ends TAPE_DAEMON_PID. A pid freed when the daemon died can be reused by any
// process, so, as with every other pid the teardown ends (marvel#1799), the
// start time recorded when the driver began must equal the one read before each
// signal. On a mismatch, or when the start time cannot be read, the pid is
// left running and the output names it.
func TestSecopsDriverFallbackTeardownEndsTheDaemonOnlyWhileItIsTheRecordedProcess(t *testing.T) {
	sleeper := func(string) *exec.Cmd { return exec.Command("sleep", "60") }
	run := func(t *testing.T, spawn func(procRoot string) *exec.Cmd, prepare func(procRoot string, pid int) map[string]string) (alive bool, out string) {
		t.Helper()
		procRoot := shorttmp.Dir(t)
		daemon := spawn(procRoot)
		if err := daemon.Start(); err != nil {
			t.Fatal(err)
		}
		gone := make(chan struct{})
		go func() { _ = daemon.Wait(); close(gone) }()
		t.Cleanup(func() { _ = daemon.Process.Kill() })
		env := map[string]string{
			"SECOPS_PROC_ROOT":   procRoot,
			"TAPE_DAEMON_PID":    strconv.Itoa(daemon.Process.Pid),
			"TAPE_TEARDOWN_WAIT": "1",
			"FAIL":               "inject",
		}
		for k, v := range prepare(procRoot, daemon.Process.Pid) {
			env[k] = v
		}
		g := runDriverGuard(t, func(string) map[string]string { return env })
		if g.status != 1 {
			t.Errorf("fallback-setup: a failed first inject must end the driver with status 1, and it exited %d; output:\n%s", g.status, g.out)
		}
		select {
		case <-gone:
			return false, g.out
		case <-time.After(4 * time.Second):
			return true, g.out
		}
	}
	named := func(out string, pid int) bool {
		return regexp.MustCompile(`left running[^\n]*[ :]` + strconv.Itoa(pid) + `( |\n|$)`).MatchString(out)
	}

	t.Run("control: the start time is unchanged, so the daemon is ended", func(t *testing.T) {
		alive, out := run(t, sleeper, func(procRoot string, pid int) map[string]string {
			fakeProc(t, procRoot, pid, "4242")
			return nil
		})
		if alive {
			t.Errorf("fallback-control: with an unchanged start time the driver must end the recorded daemon pid, and it still runs; output:\n%s", out)
		}
	})
	t.Run("the start time changed before the signal", func(t *testing.T) {
		var pidSeen int
		alive, out := run(t, sleeper, func(procRoot string, pid int) map[string]string {
			pidSeen = pid
			stat := fakeProc(t, procRoot, pid, "4242")
			// The stand-in's "stop --teardown" is the moment the pid is reused.
			return map[string]string{"REWRITE": stat, "REWRITE_TEXT": fmt.Sprintf("%d (other) S %s9999\n", pid, strings.Repeat("0 ", 18))}
		})
		if !alive {
			t.Errorf("fallback-mismatch: a pid whose start time no longer equals the recorded one is another process and must be left alone, and the driver ended it; output:\n%s", out)
		}
		if !named(out, pidSeen) {
			t.Errorf("fallback-mismatch-report: the driver must name the pid %d it left running; output:\n%s", pidSeen, out)
		}
	})
	t.Run("the start time changed before the first inject", func(t *testing.T) {
		var pidSeen int
		alive, out := run(t, sleeper, func(procRoot string, pid int) map[string]string {
			pidSeen = pid
			stat := fakeProc(t, procRoot, pid, "4242")
			// The pid is reused while the reel runs, at its first inject. The driver
			// must have recorded the start time before that, when it began.
			return map[string]string{"REWRITE": stat, "REWRITE_ON": "inject", "REWRITE_TEXT": fmt.Sprintf("%d (other) S %s9999\n", pid, strings.Repeat("0 ", 18))}
		})
		if !alive {
			t.Errorf("fallback-recorded-at-start: the start time must be recorded when the driver begins, so a pid reused during the reel is left alone, and the driver ended it; output:\n%s", out)
		}
		if !named(out, pidSeen) {
			t.Errorf("fallback-recorded-at-start-report: the driver must name the pid %d it left running; output:\n%s", pidSeen, out)
		}
	})
	t.Run("the start time changed between TERM and KILL", func(t *testing.T) {
		var pidSeen int
		spawn := func(procRoot string) *exec.Cmd {
			// The TERM itself is the moment of reuse: the trap rewrites the stat and the
			// process keeps running, so a KILL sent without a second read ends it.
			next := filepath.Join(procRoot, "next-stat")
			writeScratchFile(t, next, "0 (other) S "+strings.Repeat("0 ", 18)+"9999\n")
			return exec.Command("sh", "-c", "trap 'cat "+next+" >"+procRoot+"/'$$'/stat' TERM; while :; do sleep 0.1; done")
		}
		alive, out := run(t, spawn, func(procRoot string, pid int) map[string]string {
			pidSeen = pid
			fakeProc(t, procRoot, pid, "4242")
			return nil
		})
		if !alive {
			t.Errorf("fallback-term-to-kill: the start time must be read again before KILL, so a pid that changed after TERM is left alone, and the driver ended it; output:\n%s", out)
		}
		if !named(out, pidSeen) {
			t.Errorf("fallback-term-to-kill-report: the driver must name the pid %d it left running; output:\n%s", pidSeen, out)
		}
	})
	t.Run("the start time cannot be read", func(t *testing.T) {
		var pidSeen int
		alive, out := run(t, sleeper, func(procRoot string, pid int) map[string]string {
			pidSeen = pid
			if err := os.MkdirAll(procRoot, 0o755); err != nil {
				t.Fatal(err)
			}
			return nil
		})
		if !alive {
			t.Errorf("fallback-unreadable: a pid whose start time cannot be read cannot be shown to be the daemon and must be left alone, and the driver ended it; output:\n%s", out)
		}
		if !named(out, pidSeen) {
			t.Errorf("fallback-unreadable-report: the driver must name the pid %d it left running; output:\n%s", pidSeen, out)
		}
	})
}

// Each marvel call the driver makes inside a hop is bounded: a capture, an
// inject or a kill that never returns must end the reel inside the 10 s
// deadline plus the teardown, with the seat and the line named, and not hold
// the driver until the call ends.
func TestSecopsDriverBoundsEachMarvelCall(t *testing.T) {
	const bound = 25 * time.Second
	// A daemon the test started, with a proc entry that proves its start time, so
	// the teardown's fallback reaches "marvel stop --teardown" after the bound.
	reel3 := func(t *testing.T, extra map[string]string) func(root string) map[string]string {
		daemon := exec.Command("sleep", "60")
		if err := daemon.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = daemon.Process.Kill(); _ = daemon.Wait() })
		return func(root string) map[string]string {
			procRoot := filepath.Join(root, "proc")
			fakeProc(t, procRoot, daemon.Process.Pid, "4242")
			env := map[string]string{
				"TAPE_TEARDOWN_WAIT": "1",
				"PANE_TEXT":          reelThreeResume,
				"SECOPS_PROC_ROOT":   procRoot,
				"TAPE_DAEMON_PID":    strconv.Itoa(daemon.Process.Pid),
			}
			for k, v := range extra {
				env[k] = v
			}
			return env
		}
	}
	t.Run("control: no call hangs", func(t *testing.T) {
		g := runDriverWith(t, "3", 40*time.Second, reel3(t, nil))
		if g.timedOut || g.status != 0 {
			t.Errorf("bound-control: reel 3 against a stand-in that answers must exit 0, it exited %d (timed out: %v); output:\n%s", g.status, g.timedOut, g.out)
		}
		if !slices.Contains(g.calls, "kill secops/incident-response-commander-g1-0") {
			t.Errorf("bound-control-kill: reel 3 must kill the commander; calls: %q", g.calls)
		}
	})
	cases := []struct {
		name  string
		hang  string
		line  string
		onlyH int // hops the log must hold after the hang, -1 for no check
	}{
		{"a capture that never returns", "capture", "resuming: INC-0042 opened, owner commander", -1},
		{"a kill that never returns", "kill", "resuming: INC-0042 opened, owner commander", -1},
		{"an inject that never returns", "inject:secops/incident-response-commander-g1-0", "INC-0042 opened, owner commander", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			began := time.Now()
			g := runDriverWith(t, "3", 40*time.Second, reel3(t, map[string]string{"HANG": c.hang}))
			took := time.Since(began)
			if g.timedOut {
				t.Errorf("bound-hang: the driver must end by itself within the 10 s deadline plus the teardown (%s), and it was still running after %s (or a child it left holds the output); output:\n%s", bound, took.Round(time.Second), g.out)
				return
			}
			if g.status != 1 {
				t.Errorf("bound-status: the driver must exit 1 when a call never returns, and it exited %d; output:\n%s", g.status, g.out)
			}
			if took > bound {
				t.Errorf("bound-time: the driver must end within %s, and it took %s", bound, took.Round(time.Second))
			}
			if !strings.Contains(g.out, "secops/incident-response-commander-g1-0") || !strings.Contains(g.out, c.line) {
				t.Errorf("bound-names-seat-and-line: the driver must name the seat and the line it waited for, %q; output:\n%s", c.line, g.out)
			}
			if !slices.Contains(g.calls, "stop --teardown") {
				t.Errorf("bound-teardown: the driver must run the teardown after the bound; calls: %q", g.calls)
			}
			if c.onlyH > 0 && strings.Count(g.log, "\n") != c.onlyH {
				t.Errorf("bound-stops-at-the-hop: the log must hold %d line before the hung inject, it held %q", c.onlyH, g.log)
			}
		})
	}
}
