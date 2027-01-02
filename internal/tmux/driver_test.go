package tmux

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/requiretool"
)

func skipIfNoTmux(t *testing.T) {
	t.Helper()
	requiretool.Path(t, "tmux")
}

func TestNewDriver(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if d.binary == "" {
		t.Fatal("expected binary path")
	}
}

// With no MARVEL_TMUX_SOCKET the driver must still scope itself to a
// dedicated server. An empty socket here is the shared default tmux
// server, which is the namespace a second daemon used to destroy the
// first's fleet through. See aae-orc-by6j.
func TestNewDriverDerivesASocketWhenTheEnvIsUnset(t *testing.T) {
	skipIfNoTmux(t)
	// TestMain sets this for the whole package; clear it for this case.
	t.Setenv("MARVEL_TMUX_SOCKET", "")
	t.Setenv("HOME", t.TempDir())

	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if d.Socket() == "" {
		t.Fatal("driver fell back to the shared default tmux server")
	}
	layout, err := paths.Default()
	if err != nil {
		t.Fatalf("resolve layout: %v", err)
	}
	derived := layout.TmuxSocketName()
	if d.Socket() != derived {
		t.Errorf("socket %q, want the layout-derived %q", d.Socket(), derived)
	}
	// The derived name has to reach the -L argument, not just the field.
	args := d.cmd("list-sessions").Args
	if len(args) < 4 || args[1] != "-u" || args[2] != "-L" || args[3] != derived {
		t.Errorf("tmux args %v do not carry -u -L %s", args, derived)
	}
}

// The override has to keep working, because it is the escape hatch for
// the shared-server behavior and for per-package test isolation.
func TestNewDriverPrefersTheEnvOverride(t *testing.T) {
	skipIfNoTmux(t)
	t.Setenv("MARVEL_TMUX_SOCKET", "mxOverride")

	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if got := d.Socket(); got != "mxOverride" {
		t.Errorf("socket %q, want mxOverride", got)
	}
}

func TestSessionLifecycle(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-lifecycle"
	t.Cleanup(func() {
		_ = d.KillSession(sessionName)
	})

	// Create session
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}
	if !d.HasSession(sessionName) {
		t.Fatal("session should exist after creation")
	}

	// Idempotent create
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("idempotent new session: %v", err)
	}

	// Create a pane
	paneID, err := d.NewPane(sessionName, "sleep 300", "test-agent", map[string]string{
		"MARVEL_SESSION": "test-agent",
		"MARVEL_SOCKET":  "/tmp/test.sock",
	}, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}
	if paneID == "" {
		t.Fatal("expected pane ID")
	}

	// List panes
	panes, err := d.ListPanes(sessionName)
	if err != nil {
		t.Fatalf("list panes: %v", err)
	}
	if len(panes) < 2 {
		t.Fatalf("expected at least 2 panes (initial + created), got %d", len(panes))
	}

	// Find our pane
	found := false
	for _, p := range panes {
		if p.ID == paneID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("created pane %s not found in list", paneID)
	}

	// Kill pane
	if err := d.KillPane(paneID); err != nil {
		t.Fatalf("kill pane: %v", err)
	}

	// Kill session
	if err := d.KillSession(sessionName); err != nil {
		t.Fatalf("kill session: %v", err)
	}
	if d.HasSession(sessionName) {
		t.Fatal("session should not exist after kill")
	}
}

// TestNewSessionRaisesHistoryLimit guards the finding-005 fix (aae-orc-22sz):
// marvel-created sessions must not inherit tmux's 2000-line history-limit
// default, which starved capture-pane scrapes to ~20% coverage. NewSession
// raises it to DefaultHistoryLimit; the created session must report that.
func TestNewSessionRaisesHistoryLimit(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-history-limit"
	t.Cleanup(func() { _ = d.KillSession(sessionName) })
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	got, err := d.ShowOption(sessionName, "history-limit")
	if err != nil {
		t.Fatalf("show-options history-limit: %v", err)
	}
	if got == "2000" {
		t.Fatal("session inherited tmux default history-limit 2000; capture-pane scrapes would lose ~80% of scrollback (finding-005)")
	}
	if want := strconv.Itoa(DefaultHistoryLimit); got != want {
		t.Fatalf("history-limit = %q, want %q", got, want)
	}
}

func TestListSessions(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-list-sessions"
	t.Cleanup(func() {
		_ = d.KillSession(sessionName)
	})
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	names, err := d.ListSessions()
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	var found bool
	for _, n := range names {
		if n == sessionName {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %q in %v", sessionName, names)
	}
}

func TestHasPane(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-haspane"
	t.Cleanup(func() {
		_ = d.KillSession(sessionName)
	})
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	paneID, err := d.NewPane(sessionName, "sleep 60", "haspane-test", nil, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}

	if !d.HasPane(paneID) {
		t.Fatalf("expected HasPane(%s)=true for live pane", paneID)
	}

	// Regression guard — ArcavenAE/marvel#10. Kill the pane; HasPane
	// must report false. The old implementation used display-message -p
	// which returned exit 0 even for dead panes, so ReapDead never
	// reaped and orphan sessions stayed 'running/unknown' forever.
	if err := d.KillPane(paneID); err != nil {
		t.Fatalf("kill pane: %v", err)
	}
	if d.HasPane(paneID) {
		t.Fatalf("HasPane(%s)=true after kill-pane — should be false", paneID)
	}
}

func TestSendKeys(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-sendkeys"
	t.Cleanup(func() {
		_ = d.KillSession(sessionName)
	})

	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	// Create a pane running cat (will echo what we send)
	paneID, err := d.NewPane(sessionName, "cat", "sendkeys-test", nil, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}

	// Send literal text without enter — should not error
	if err := d.SendKeys(paneID, "hello marvel", true, false); err != nil {
		t.Fatalf("send-keys literal: %v", err)
	}

	// Send with enter
	if err := d.SendKeys(paneID, "world", true, true); err != nil {
		t.Fatalf("send-keys with enter: %v", err)
	}

	// Send non-literal (interpreted) — e.g., special key name
	if err := d.SendKeys(paneID, "Enter", false, false); err != nil {
		t.Fatalf("send-keys interpreted: %v", err)
	}

	// Send to non-existent pane should fail
	if err := d.SendKeys("%99999", "test", true, false); err == nil {
		t.Fatal("expected error sending to non-existent pane")
	}
}

// TestSendKeysConcurrentInjectNoInterleave drives many goroutines
// injecting distinct markers into ONE pane at once, each as a literal
// text plus Enter. SendKeys issues the text and its Enter as two separate
// tmux invocations (the Enter must be a distinct non-literal keypress so a
// paste-aware composer submits it, aae-orc-2uiw9). Without serialization, a
// concurrent inject could land its text between another call's text and
// Enter, merging two markers onto one line. The per-pane lock, held for the
// whole SendKeys call, keeps the text and its Enter atomic against other
// injects, so every marker must land on its own line. This test guards that
// the lock, not a single invocation, is the interleave guarantee.
//
// The pane runs cat, which echoes each completed line, so a marker shows
// up on its echoed input line and on cat's output line; both must carry
// exactly one marker.
func TestSendKeysConcurrentInjectNoInterleave(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-inject-race"
	t.Cleanup(func() { _ = d.KillSession(sessionName) })
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}
	paneID, err := d.NewPane(sessionName, "cat", "inject-race", nil, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}

	const workers = 16
	markers := make([]string, workers)
	for i := range markers {
		markers[i] = fmt.Sprintf("MK%03d", i)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.SendKeys(paneID, markers[i], true, true); err != nil {
				errCh <- fmt.Errorf("inject %s: %w", markers[i], err)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent inject failed: %v", err)
	}

	// Wait until every marker has been echoed back at least once.
	var content string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if !d.HasPane(paneID) {
			t.Fatalf("pane %s vanished before capture", paneID)
		}
		c, cerr := d.CapturePaneRange(paneID, -1000, 1000)
		if cerr == nil && allPresent(c, markers) {
			content = c
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if content == "" {
		last, _ := d.CapturePaneRange(paneID, -1000, 1000)
		t.Fatalf("not all markers appeared within deadline; last capture:\n%s", last)
	}

	// No captured line may carry more than one marker — that is the
	// interleave the fix prevents.
	for _, line := range strings.Split(content, "\n") {
		if n := countMarkers(line, markers); n > 1 {
			t.Errorf("line %q carries %d markers, want at most 1 (text/Enter interleaved)", line, n)
		}
	}
}

func allPresent(content string, markers []string) bool {
	for _, m := range markers {
		if !strings.Contains(content, m) {
			return false
		}
	}
	return true
}

func countMarkers(line string, markers []string) int {
	n := 0
	for _, m := range markers {
		n += strings.Count(line, m)
	}
	return n
}

func TestCapturePane(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-capture"
	t.Cleanup(func() {
		_ = d.KillSession(sessionName)
	})

	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	// Create a pane with a shell that stays alive, then echo into it
	paneID, err := d.NewPane(sessionName, "sh", "capture-test", nil, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}

	// Send a command that produces known output
	if err := d.SendKeys(paneID, "echo 'MARVEL_CAPTURE_TEST'", true, true); err != nil {
		t.Fatalf("send echo command: %v", err)
	}

	// Give the command time to execute and render
	_ = exec.Command("sleep", "0.3").Run()

	// Capture pane content
	content, err := d.CapturePane(paneID)
	if err != nil {
		t.Fatalf("capture-pane: %v", err)
	}

	if content == "" {
		t.Fatal("expected non-empty pane content")
	}

	// Capture non-existent pane should fail
	if _, err := d.CapturePane("%99999"); err == nil {
		t.Fatal("expected error capturing non-existent pane")
	}
}

func TestCapturePaneRange(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-capture-range"
	t.Cleanup(func() {
		_ = d.KillSession(sessionName)
	})

	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	paneID, err := d.NewPane(sessionName, "sh", "range-test", nil, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}

	if err := d.SendKeys(paneID, "echo 'LINE_TEST'", true, true); err != nil {
		t.Fatalf("send echo: %v", err)
	}

	// Poll until content is actually rendered instead of sleep-then-
	// capture: tmux send-keys returning isn't a guarantee the shell has
	// executed, and a blanket sleep hides real problems. If the pane
	// disappears mid-wait (shell exited) surface that as a fatal — the
	// test's job is to exercise capture on a live pane.
	var content string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !d.HasPane(paneID) {
			t.Fatalf("pane %s vanished before capture — investigate shell behavior", paneID)
		}
		c, err := d.CapturePaneRange(paneID, 0, 4)
		if err == nil && strings.Contains(c, "LINE_TEST") {
			content = c
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if content == "" {
		_, err := d.CapturePaneRange(paneID, 0, 4)
		t.Fatalf("capture-pane range did not see LINE_TEST within deadline: lastErr=%v", err)
	}
}

// TestDriverConcurrentUse exercises the production pattern: many
// goroutines sharing one Driver and one tmux server, each owning its
// own session and performing the full create-inject-capture-teardown
// motion. Proves the driver (and tmux itself) serializes safely under
// concurrent use — not a 'tests don't race each other' isolation fix
// but a 'marvel daemon handles N concurrent RPCs' guarantee.
//
// Each goroutine owns its own session; no goroutine touches another's
// pane IDs. Failures here indicate a real driver-level concurrency
// bug, not a test flake.
func TestDriverConcurrentUse(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	const workers = 8
	const opsPerWorker = 3

	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for w := 0; w < workers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			sessionName := fmt.Sprintf("marvel-test-concurrent-%d", w)
			defer func() { _ = d.KillSession(sessionName) }()

			if err := d.NewSession(sessionName); err != nil {
				errCh <- fmt.Errorf("worker %d new-session: %w", w, err)
				return
			}

			for op := 0; op < opsPerWorker; op++ {
				paneID, err := d.NewPane(sessionName,
					fmt.Sprintf("sleep %d", 30+op), // long-running so pane stays alive
					fmt.Sprintf("worker-%d-op-%d", w, op), nil, false)
				if err != nil {
					errCh <- fmt.Errorf("worker %d op %d new-pane: %w", w, op, err)
					return
				}
				if !d.HasPane(paneID) {
					errCh <- fmt.Errorf("worker %d op %d HasPane(%s)=false right after NewPane", w, op, paneID)
					return
				}
				// Inject something and immediately read it back.
				marker := fmt.Sprintf("CONCURRENT-%d-%d", w, op)
				if err := d.SendKeys(paneID, marker, true, false); err != nil {
					errCh <- fmt.Errorf("worker %d op %d send-keys: %w", w, op, err)
					return
				}
				if _, err := d.CapturePane(paneID); err != nil {
					errCh <- fmt.Errorf("worker %d op %d capture: %w", w, op, err)
					return
				}
				// Kill our own pane. Production pattern: sessions clean
				// up their own panes; we do not reach into another
				// worker's sessions.
				if err := d.KillPane(paneID); err != nil {
					errCh <- fmt.Errorf("worker %d op %d kill-pane: %w", w, op, err)
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	var failures []string
	for err := range errCh {
		failures = append(failures, err.Error())
	}
	if len(failures) > 0 {
		t.Fatalf("concurrent use produced %d failures:\n  %s", len(failures), strings.Join(failures, "\n  "))
	}
}

func TestPanePID(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}

	sessionName := "marvel-test-panepid"
	t.Cleanup(func() { _ = d.KillSession(sessionName) })
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	paneID, err := d.NewPane(sessionName, "sleep 300", "panepid-test", nil, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}

	pid, err := d.PanePID(paneID)
	if err != nil {
		t.Fatalf("pane pid: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("pane pid = %d, want a positive pid", pid)
	}

	// The same value ListPanes reports, since both read pane_pid.
	panes, err := d.ListPanes(sessionName)
	if err != nil {
		t.Fatalf("list panes: %v", err)
	}
	var listed string
	for _, p := range panes {
		if p.ID == paneID {
			listed = p.PID
		}
	}
	if listed != fmt.Sprintf("%d", pid) {
		t.Errorf("PanePID reported %d, ListPanes reported %q", pid, listed)
	}

	if err := d.KillPane(paneID); err != nil {
		t.Fatalf("kill pane: %v", err)
	}
	if _, err := d.PanePID(paneID); err == nil {
		t.Error("PanePID succeeded for a killed pane, want error")
	}
}

// A headless window is kept after its command exits so the exit status
// can be read back; an interactive window closes as before. This is the
// tmux half of aae-orc-bxeh (ADR-010): pane_dead_status through the same
// new-window form marvel launches with. Measured on tmux 3.0a through
// 3.7b; the status is reliable from 3.5 (0 of 50 lost) and lossy below
// it, which is why an empty status is never read as a verdict.
func TestPaneStatusCarriesExitStatusForKeptWindow(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	sessionName := "marvel-test-pane-status"
	t.Cleanup(func() { _ = d.KillSession(sessionName) })
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}

	got, err := d.cmd("show-options", "-g", "-v", "remain-on-exit").Output()
	if err != nil || strings.TrimSpace(string(got)) != "on" {
		t.Fatalf("server-global remain-on-exit = %q (%v), want on", strings.TrimSpace(string(got)), err)
	}

	// Kept window, non-zero exit: still listed, dead, status carried.
	kept, err := d.NewPane(sessionName, "sh -c 'exit 3' > /dev/null < /dev/null", "kept", nil, true)
	if err != nil {
		t.Fatalf("new pane (kept): %v", err)
	}
	lossy := tmuxLosesExitStatus(t)
	st := waitExitStatus(t, d, kept, lossy, 3*time.Second)
	if !st.Exists || !st.Dead || !st.Created {
		t.Fatalf("kept pane status = %+v, want exists, dead, created", st)
	}
	if err := keptExitStatusError(st, lossy); err != nil {
		t.Fatal(err)
	}
	if st.ExitStatus == "" {
		t.Logf("tmux below 3.5 lost the kept pane's exit status; empty reads as unknown")
	}
	if d.HasPane(kept) {
		t.Fatalf("HasPane(%s) = true for a dead pane; liveness must read pane_dead", kept)
	}

	// Closed window: gone entirely, no status to read. An interactive window
	// keeps a dead pane only inside the early-exit window (aae-orc-2t0sg), so
	// the window is shortened and the command outlives it.
	d.earlyExitWindow = 300 * time.Millisecond
	closed, err := d.NewPane(sessionName, "sh -c 'sleep 1; exit 3' > /dev/null < /dev/null", "closed", nil, false)
	if err != nil {
		t.Fatalf("new pane (closed): %v", err)
	}
	st = waitPaneStatus(t, d, closed, func(s PaneStatus) bool { return !s.Exists })
	if st.Exists {
		t.Fatalf("closed pane status = %+v, want gone", st)
	}

	// A live pane reads alive, not dead, and carries no status.
	live, err := d.NewPane(sessionName, "sleep 60", "live", nil, true)
	if err != nil {
		t.Fatalf("new pane (live): %v", err)
	}
	st, err = d.PaneStatus(live)
	if err != nil || !st.Exists || st.Dead || st.ExitStatus != "" {
		t.Fatalf("live pane status = %+v (%v), want exists, not dead, no status", st, err)
	}
	if !d.HasPane(live) {
		t.Fatalf("HasPane(%s) = false for a live pane", live)
	}
}

// The switch that closes an interactive window after the early-exit window
// must not outlive its server. The socket name is the process's, so every
// server the process starts after one ends shares it, and tmux numbers panes
// from %0 again in the new server. A switch left over from the old server then
// lands on whichever pane of the new server has the same id and turns its
// remain-on-exit off, which loses the exit status of a headless job and the
// crash record of a seat (aae-orc-2t0sg: internal/team failed under load, only
// in a package run longer than the window).
func TestEarlyExitSwitchDoesNotReachAPaneOfALaterServer(t *testing.T) {
	earlyExitSwitchStaysInItsServer(t, "marvel-test-early-switch", func(t *testing.T, d *Driver) {
		if err := d.KillServer(); err != nil {
			t.Fatalf("kill server one: %v", err)
		}
	})
}

// The same, when server one ends without cleaning up after itself: a crash or
// an outside kill -9 leaves the run-shell job running as an orphan, and the
// orphan still holds the socket path of the server that spawned it. A later
// server on that path would answer it.
func TestEarlyExitSwitchDoesNotReachAPaneOfALaterServerAfterAKill9(t *testing.T) {
	earlyExitSwitchStaysInItsServer(t, "marvel-test-early-kill9", func(t *testing.T, d *Driver) {
		out, err := d.cmd("display-message", "-p", "#{pid}").Output()
		if err != nil {
			t.Fatalf("read server one's pid: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil || pid <= 1 {
			t.Fatalf("server one's pid = %q (%v)", strings.TrimSpace(string(out)), err)
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatalf("kill -9 server one (%d): %v", pid, err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("server one (%d) still alive after kill -9", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

// earlyExitSwitchStaysInItsServer runs the case both tests share: an
// interactive pane in server one whose switch is due in one second, server one
// ended by end, then server two on the same socket with a kept pane of the same
// id, and a wait past the window.
func earlyExitSwitchStaysInItsServer(t *testing.T, session string, end func(*testing.T, *Driver)) {
	t.Helper()
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	d.earlyExitWindow = time.Second
	t.Cleanup(func() { _ = d.KillServer() })

	// Server one: an interactive pane, whose switch is due in one second.
	if err := d.NewSession(session); err != nil {
		t.Fatalf("new session (server one): %v", err)
	}
	first, err := d.NewPane(session, "sleep 60", "first", nil, false)
	if err != nil {
		t.Fatalf("new pane (server one): %v", err)
	}
	end(t, d)

	// Server two, same socket and the same steps, so the same pane id. A kept
	// pane takes no switch of its own: whatever turns its option off came from
	// server one.
	if err := d.NewSession(session); err != nil {
		t.Fatalf("new session (server two): %v", err)
	}
	second, err := d.NewPane(session, "sleep 60", "second", nil, true)
	if err != nil {
		t.Fatalf("new pane (server two): %v", err)
	}
	if second != first {
		t.Fatalf("server two's pane = %s, server one's = %s: the case needs the same id", second, first)
	}

	time.Sleep(2 * time.Second) // past the window server one's pane was given

	got, err := d.cmd("show-options", "-p", "-A", "-v", "-t", second, "remain-on-exit").Output()
	if err != nil {
		t.Fatalf("show remain-on-exit of %s: %v", second, err)
	}
	if v := strings.TrimSpace(string(got)); v != "on" {
		t.Errorf("remain-on-exit of server two's pane %s = %q after server one's window passed, want on", second, v)
	}
}

// The job's command line goes through tmux's format expansion and then the
// shell. A # in the binary path must reach the shell as a #, a quote must stay
// quoted, and the pid guard must be the one expansion that is meant to happen.
func TestEarlyExitSwitchScriptSurvivesFormatExpansionAndQuoting(t *testing.T) {
	d := &Driver{binary: "/o'dd #dir/tmux", earlyExitWindow: 1500 * time.Millisecond}
	got := d.earlyExitSwitchScript("%7")
	for _, want := range []string{
		"sleep 1.500; ",
		`'/o'\''dd ##dir/tmux' display-message -p '##{pid}'`,
		`= '#{pid}' ]`,
		`&& '/o'\''dd ##dir/tmux' set-option -t '%7' remain-on-exit off`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("script = %q, want it to contain %q", got, want)
		}
	}
}

// A line wider than the pane wraps. The plain ranged read returns it as
// several lines; the joined read returns it as one.
func TestCapturePaneRangeJoinedReturnsAWrappedLineWhole(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	session := "marvel-test-capture-joined"
	t.Cleanup(func() { _ = d.KillSession(session) })
	if err := d.NewSession(session); err != nil {
		t.Fatalf("new session: %v", err)
	}
	long := strings.Repeat("0123456789abcdefghij", 10) // 200 characters
	paneID, err := d.NewPane(session, "printf '%s\\n' "+long+"; sleep 30", "wide", nil, true)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}
	var plain, joined string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		plain, err = d.CapturePaneRange(paneID, -100, 100)
		if err == nil && strings.Contains(plain, long[len(long)-20:]) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(plain, long[len(long)-20:]) {
		t.Fatalf("the pane never printed the long line: %q (%v)", plain, err)
	}
	joined, err = d.CapturePaneRangeJoined(paneID, -100, 100)
	if err != nil {
		t.Fatalf("joined capture: %v", err)
	}
	if strings.Contains(plain, long) {
		t.Fatalf("the plain read already holds the whole line, so the pane is wider than the case needs: %q", plain)
	}
	if !strings.Contains(joined, long) {
		t.Errorf("joined read = %q, want the 200-character line whole", joined)
	}
}

// tmuxLosesExitStatus reports whether the installed tmux is older than 3.5,
// where a finished pane's pane_dead_status can be lost for good (the
// PaneStatus type comment; 30 of 100 runs on 3.4, marvel#424). A version it
// cannot parse counts as recent, so an unknown build keeps the strict check.
func tmuxLosesExitStatus(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command("tmux", "-V").Output()
	if err != nil {
		t.Fatalf("tmux -V: %v", err)
	}
	major, minor, ok := parseTmuxVersion(string(out))
	if !ok {
		return false
	}
	return major < 3 || (major == 3 && minor < 5)
}

// parseTmuxVersion reads the major and minor numbers from `tmux -V` output
// such as "tmux 3.4", "tmux 3.5a" or "tmux next-3.6".
func parseTmuxVersion(v string) (major, minor int, ok bool) {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "tmux "))
	v = strings.TrimPrefix(v, "next-")
	maj, rest, found := strings.Cut(v, ".")
	if !found {
		return 0, 0, false
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	major, errMaj := strconv.Atoi(maj)
	minor, errMin := strconv.Atoi(rest[:end])
	if errMaj != nil || errMin != nil {
		return 0, 0, false
	}
	return major, minor, true
}

func TestParseTmuxVersion(t *testing.T) {
	cases := []struct {
		in           string
		major, minor int
		ok           bool
	}{
		{"tmux 3.4\n", 3, 4, true},
		{"tmux 3.5a", 3, 5, true},
		{"tmux 3.7b\n", 3, 7, true},
		{"tmux 3.0a", 3, 0, true},
		{"tmux next-3.6", 3, 6, true},
		{"tmux 2.9", 2, 9, true},
		{"tmux master", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, c := range cases {
		major, minor, ok := parseTmuxVersion(c.in)
		if major != c.major || minor != c.minor || ok != c.ok {
			t.Errorf("parseTmuxVersion(%q) = %d, %d, %v; want %d, %d, %v", c.in, major, minor, ok, c.major, c.minor, c.ok)
		}
	}
}

func waitPaneStatus(t *testing.T, d paneStatusReader, paneID string, done func(PaneStatus) bool) PaneStatus {
	t.Helper()
	return waitPaneStatusWithin(t, d, paneID, done, 3*time.Second)
}

// paneStatusReader is the one read the waits below need, so a test can script
// what tmux answers.
type paneStatusReader interface {
	PaneStatus(paneID string) (PaneStatus, error)
}

func waitPaneStatusWithin(t *testing.T, d paneStatusReader, paneID string, done func(PaneStatus) bool, limit time.Duration) PaneStatus {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		st, err := d.PaneStatus(paneID)
		if err != nil {
			t.Fatalf("pane status %s: %v", paneID, err)
		}
		if done(st) || time.Now().After(deadline) {
			return st
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitExitStatus waits until a kept pane reads dead and its exit status is
// there. tmux marks the pane dead when its terminal closes and records the
// status when it reaps the process, so the status can be late. On a lossy
// tmux it may never come, so the first dead read is returned. A status that
// has not arrived within limit is returned empty, for the caller to judge.
func waitExitStatus(t *testing.T, d paneStatusReader, paneID string, lossy bool, limit time.Duration) PaneStatus {
	t.Helper()
	return waitPaneStatusWithin(t, d, paneID, func(s PaneStatus) bool {
		return s.Dead && (lossy || s.ExitStatus != "")
	}, limit)
}

// keptExitStatusError is the verdict on the status of a kept pane that ran
// `exit 3`. Below tmux 3.5 an empty status is UNKNOWN, lost for good in a
// share of runs, not late (marvel#424).
func keptExitStatusError(st PaneStatus, lossy bool) error {
	if st.ExitStatus == "3" || (st.ExitStatus == "" && lossy) {
		return nil
	}
	return fmt.Errorf("kept pane exit status = %q, want 3", st.ExitStatus)
}

// scriptedPane answers PaneStatus from a list, repeating the last entry.
type scriptedPane struct {
	answers []PaneStatus
	reads   int
}

func (p *scriptedPane) PaneStatus(string) (PaneStatus, error) {
	st := p.answers[min(p.reads, len(p.answers)-1)]
	p.reads++
	return st, nil
}

// tmux closes a pane's terminal and reaps its process on separate events, so
// a pane can read dead before its exit status is there (marvel#1324).
func TestWaitExitStatusReadsOnUntilALateStatusArrives(t *testing.T) {
	// Late by several reads, so that a single retry is not enough.
	empty := PaneStatus{Exists: true, Dead: true}
	d := &scriptedPane{answers: []PaneStatus{
		empty, empty, empty, empty,
		{Exists: true, Dead: true, ExitStatus: "3"},
	}}
	st := waitExitStatus(t, d, "%1", false, 3*time.Second)
	if err := keptExitStatusError(st, false); err != nil {
		t.Fatalf("a status that arrives on the fifth read: %v", err)
	}
}

func TestWaitExitStatusStillFailsAStatusThatNeverArrives(t *testing.T) {
	d := &scriptedPane{answers: []PaneStatus{{Exists: true, Dead: true}}}
	st := waitExitStatus(t, d, "%1", false, 200*time.Millisecond)
	if d.reads < 2 {
		t.Fatalf("read the pane %d time(s), want it read on until the limit", d.reads)
	}
	if err := keptExitStatusError(st, false); err == nil {
		t.Fatalf("a status that never arrives passed: %+v", st)
	}
}

func TestWaitExitStatusDoesNotWaitOnALossyTmux(t *testing.T) {
	d := &scriptedPane{answers: []PaneStatus{{Exists: true, Dead: true}}}
	st := waitExitStatus(t, d, "%1", true, 3*time.Second)
	if d.reads != 1 {
		t.Fatalf("read the pane %d time(s), want 1", d.reads)
	}
	if err := keptExitStatusError(st, true); err != nil {
		t.Fatalf("an empty status below tmux 3.5: %v", err)
	}
}

// TestKillPaneOnGonePaneIsErrPaneGone: a kill aimed at a pane tmux does not
// know is distinguishable from a kill that failed, so session teardown can
// finish for the first and keep the row for the second (marvel#364).
func TestKillPaneOnGonePaneIsErrPaneGone(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	const name = "test-killpane-gone"
	if err := d.NewSession(name); err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = d.KillSession(name) })

	err = d.KillPane("%987654")
	if !errors.Is(err, ErrPaneGone) {
		t.Fatalf("KillPane on an unknown pane = %v, want ErrPaneGone", err)
	}
}

// The ranged escapes capture keeps the attributes the plain ranged capture
// drops, over the same bounds (marvel#571).
func TestCapturePaneRangeEscapesKeepsDimText(t *testing.T) {
	skipIfNoTmux(t)
	d, err := NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	sessionName := "marvel-test-capture-range-escapes"
	t.Cleanup(func() { _ = d.KillSession(sessionName) })
	if err := d.NewSession(sessionName); err != nil {
		t.Fatalf("new session: %v", err)
	}
	paneID, err := d.NewPane(sessionName, "sh", "range-escapes", nil, false)
	if err != nil {
		t.Fatalf("new pane: %v", err)
	}
	// Octal escapes: POSIX printf reads them in every sh. The short sleep makes the
	// output land after the echo of the command, which is the order that exposed
	// the old wait.
	if err := d.SendKeys(paneID, `sleep 0.3; printf '\033[2mDIMTEXT\033[0m\n'`, true, true); err != nil {
		t.Fatalf("send printf: %v", err)
	}
	// Wait on the escapes capture itself, for the dim attribute followed by the
	// text, then take the plain one. Two things made the old wait flaky: the
	// escapes capture was taken first and the wait ran on the plain one, so the
	// text could be drawn between the two; and "DIMTEXT" also appears in the
	// echo of the typed command, so waiting on the word alone could stop before
	// printf had run. A real ESC before the word only comes from printf's output.
	deadline := time.Now().Add(5 * time.Second)
	var esc string
	for time.Now().Before(deadline) {
		esc, _ = d.CapturePaneRangeEscapes(paneID, 0, 4)
		if strings.Contains(esc, "\x1b[2mDIMTEXT") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(esc, "\x1b[2mDIMTEXT") {
		t.Fatalf("the ranged escapes capture never showed the dim text: %q", esc)
	}
	plain, _ := d.CapturePaneRange(paneID, 0, 4)
	if strings.Contains(plain, "\x1b") {
		t.Errorf("the plain ranged capture carries an escape: %q", plain)
	}
}
