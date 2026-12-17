package session

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/tmux"
)

// An interactive pane that dies soon after spawn keeps its exit status and a
// capped tail of its output (aae-orc-2t0sg, I-1074). On 2026-12-04 a launcher
// refused to start three times in a row, and marvel recorded only "window
// closed", because the interactive contract closes the window on exit and tmux
// takes the status and the output with it. The reason had to be found from
// outside, hours later.
//
// The interactive window still closes on exit once the seat has run past the
// early-exit window, so a healthy seat that ends later reads as before.

// earlyExitHarness is a real tmux server, a manager and an event ring.
type earlyExitHarness struct {
	driver *tmux.Driver
	mgr    *Manager
	ring   *events.Ring
	store  *api.Store
	ws     string
}

func newEarlyExitHarness(t *testing.T, ws string) *earlyExitHarness {
	t.Helper()
	skipIfNoTmux(t)
	store := api.NewStore()
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	mgr := NewManager(store, driver)
	ring := events.NewRing(32)
	mgr.Events = ring
	t.Cleanup(func() { _ = mgr.CleanupWorkspace(ws) })
	return &earlyExitHarness{driver: driver, mgr: mgr, ring: ring, store: store, ws: ws}
}

// create starts an interactive session that runs script under sh -c.
func (h *earlyExitHarness) create(t *testing.T, name, script string) *api.Session {
	t.Helper()
	sess := &api.Session{
		Name: name, Workspace: h.ws, Team: "seats", Role: name,
		Runtime: api.Runtime{
			Name: "sh", Command: "sh", Args: []string{"-c", script},
			Mode: api.RuntimeModeInteractive,
		},
	}
	if err := h.mgr.Create(sess); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return sess
}

// waitEnded polls until the pane no longer reads as a running process.
func (h *earlyExitHarness) waitEnded(t *testing.T, paneID string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if st, _ := h.driver.PaneStatus(paneID); !st.Exists || st.Dead {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pane %s still running after %s", paneID, within)
}

// crashedMessage reaps once and returns the one session.crashed message.
func (h *earlyExitHarness) crashedMessage(t *testing.T, key string) string {
	t.Helper()
	reaped := h.mgr.ReapDead()
	if len(reaped) != 1 || reaped[0].Key != key {
		t.Fatalf("ReapDead = %v, want exactly %s", reaped, key)
	}
	crashed := h.ring.Snapshot(events.Filter{Kind: events.KindSessionCrashed}, 0)
	if len(crashed) != 1 || crashed[0].Session != key {
		t.Fatalf("session.crashed events = %+v, want one for %s", crashed, key)
	}
	return crashed[0].Message
}

// The case from 2026-12-04: a launcher prints why it refused and exits 3 about
// two seconds after spawn. The one-second sleep keeps the case clear of the
// moment between new-window and the switch to close-on-exit, where a faster
// exit already kept its status by luck. The event must carry the status and the line, and the stored session
// must carry the status.
func TestEarlyInteractiveExitKeepsTheStatusAndTheLastLine(t *testing.T) {
	h := newEarlyExitHarness(t, "test-early-exit-line")
	sess := h.create(t, "launcher", "sleep 1; echo 'cast-launch: slice.sh refused the cast; not starting the harness' >&2; exit 3")
	h.waitEnded(t, sess.PaneID, 3*time.Second)

	msg := h.crashedMessage(t, sess.Key())
	if !strings.Contains(msg, "exited 3") {
		t.Errorf("session.crashed message = %q, want it to say \"exited 3\"", msg)
	}
	if !strings.Contains(msg, "slice.sh refused the cast; not starting the harness") {
		t.Errorf("session.crashed message = %q, want the launcher's last line", msg)
	}
	got, err := h.store.GetSession(sess.Key())
	if err != nil {
		t.Fatalf("crashed session must stay in the store: %v", err)
	}
	if got.State != api.SessionCrashed || got.ExitStatus != "3" {
		t.Errorf("session = state %s exit %q, want crashed / 3", got.State, got.ExitStatus)
	}
	if st, _ := h.driver.PaneStatus(sess.PaneID); st.Exists {
		t.Errorf("dead pane %s was not reclaimed after its status and tail were read", sess.PaneID)
	}
}

// The tail is bounded, and a credential in it never reaches the event.
func TestEarlyInteractiveExitTailIsCappedAndScrubbed(t *testing.T) {
	h := newEarlyExitHarness(t, "test-early-exit-scrub")
	script := `sleep 1; i=0; while [ $i -lt 60 ]; do echo "noise line $i padding padding padding padding padding"; i=$((i+1)); done; ` +
		`echo 'ANTHROPIC_API_KEY=sk-ant-api03-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789'; ` +
		`echo 'Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payloadpayloadpayload.signaturesignature'; ` +
		`echo 'final line: gave up'; exit 7`
	sess := h.create(t, "noisy", script)
	h.waitEnded(t, sess.PaneID, 3*time.Second)

	msg := h.crashedMessage(t, sess.Key())
	if !strings.Contains(msg, "exited 7") || !strings.Contains(msg, "final line: gave up") {
		t.Errorf("session.crashed message = %q, want \"exited 7\" and the final line", msg)
	}
	for _, secret := range []string{"sk-ant-api03", "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789", "eyJhbGciOiJIUzI1NiJ9", "signaturesignature"} {
		if strings.Contains(msg, secret) {
			t.Errorf("session.crashed message carries a credential fragment %q: %q", secret, msg)
		}
	}
	const capBytes = 2048
	if len(msg) > capBytes {
		t.Errorf("session.crashed message is %d bytes, want at most %d", len(msg), capBytes)
	}
	if strings.Contains(msg, "noise line 0 ") {
		t.Errorf("session.crashed message carries output from the start of the run, want only the tail: %q", msg)
	}
}

// A line wider than the pane is wrapped by tmux into several lines, and read
// without the join flag each piece is scrubbed on its own: the piece that has
// the name is replaced, and the rest of the value, which has no name and is too
// short or too uniform for the opaque rule, would be stored as written. The
// tail is read joined, so the scrub sees the whole line.
func TestEarlyInteractiveExitTailScrubsASecretThatWrapped(t *testing.T) {
	h := newEarlyExitHarness(t, "test-early-exit-wrap")
	// 150 characters of lower-case hex: wider than an 80-column pane, and in
	// no piece mixed-case, so only the name on the first piece marks it.
	secret := strings.Repeat("0123456789abcdef", 10)[:150]
	sess := h.create(t, "wrapper", "sleep 1; echo 'token="+secret+"'; echo 'final line: gave up'; exit 3")
	h.waitEnded(t, sess.PaneID, 3*time.Second)

	msg := h.crashedMessage(t, sess.Key())
	// Pieces from the middle and the end of the value, past the first line.
	for _, piece := range []string{secret[100:120], secret[130:150]} {
		if strings.Contains(msg, piece) {
			t.Errorf("session.crashed message carries part of a wrapped secret %q: %q", piece, msg)
		}
	}
	if !strings.Contains(msg, "token="+redacted) {
		t.Errorf("session.crashed message = %q, want the named value replaced as one piece", msg)
	}
	if !strings.Contains(msg, "final line: gave up") {
		t.Errorf("session.crashed message = %q, want the final line kept", msg)
	}
}

// Control: a seat that has run past the early-exit window ends as it always
// did. The window closes on exit, so the event says "window closed" and the
// stored session carries no status. This passes before the change and must
// keep passing, and it is what shows the early-exit window really ends. It
// waits out the 30 s window, so it is skipped under -short.
func TestInteractiveExitAfterTheEarlyWindowClosesAsToday(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the 30 s early-exit window")
	}
	t.Parallel()
	h := newEarlyExitHarness(t, "test-early-exit-late")
	sess := h.create(t, "steady", "sleep 33; echo 'late goodbye'; exit 5")
	h.waitEnded(t, sess.PaneID, 40*time.Second)

	msg := h.crashedMessage(t, sess.Key())
	if !strings.Contains(msg, "window closed") {
		t.Errorf("session.crashed message = %q, want \"window closed\" for a seat that ran past the window", msg)
	}
	if strings.Contains(msg, "late goodbye") || strings.Contains(msg, "exited 5") {
		t.Errorf("session.crashed message = %q, want no status or output for a seat that ran past the window", msg)
	}
	got, err := h.store.GetSession(sess.Key())
	if err != nil {
		t.Fatalf("crashed session must stay in the store: %v", err)
	}
	if got.ExitStatus != "" {
		t.Errorf("exit status = %q, want none for a window that closed", got.ExitStatus)
	}
}

// Control: a seat that is still running is never reaped, early or late.
func TestARunningInteractiveSeatIsNotReaped(t *testing.T) {
	h := newEarlyExitHarness(t, "test-early-exit-alive")
	sess := h.create(t, "alive", "sleep 60")
	if reaped := h.mgr.ReapDead(); len(reaped) != 0 {
		t.Fatalf("ReapDead reaped a running seat: %v", reaped)
	}
	if st, _ := h.driver.PaneStatus(sess.PaneID); !st.Exists || st.Dead {
		t.Fatalf("running seat pane = %+v, want a live pane", st)
	}
}
