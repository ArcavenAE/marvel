package team

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/usage"
)

// earlyStopRig fires once a scheduled claude role whose run reports an error in
// its end event and exits 0, and waits for the run's record.
func earlyStopRig(t *testing.T, ws, onFailure string) *clockRig {
	t.Helper()
	script := filepath.Join(t.TempDir(), "stub-claude")
	body := "#!/bin/sh\necho '{\"type\":\"result\",\"subtype\":\"error_max_turns\",\"is_error\":true,\"session_id\":\"run-1\"}'\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	rt := api.Runtime{Name: "claude", Command: script, Mode: api.RuntimeModeHeadless, Prompt: "refresh"}
	r := newClockRig(t, ws, time.Date(2026, 10, 1, 6, 0, 0, 0, time.UTC),
		clockRole("Etc/UTC", rt, func(p *api.SchedulePolicy) { p.Retries, p.OnFailure = 1, onFailure }))
	r.mgr.Usage = usage.New(r.store, usage.NewResolver(usage.DefaultTable()))
	r.mgr.StreamDir = filepath.Join(t.TempDir(), "streams")
	r.ctrl.ReconcileOnce()
	r.clock.Advance(17*time.Minute + 30*time.Second)
	r.ctrl.ReconcileOnce()
	r.settle(t, "the run is recorded", func() bool { return len(r.status().History) == 1 })
	if got := r.status().History[0].ExitStatus; got != "0" {
		t.Skipf("exit status %q: this host's tmux does not report exit 0", got)
	}
	return r
}

// A run that stops early and exits 0 is failed, settles its firing with no
// retry, and leaves the next firing to run as declared.
func TestRunThatStopsEarlySettlesItsFiring(t *testing.T) {
	r := earlyStopRig(t, "test-clock-early-stop", api.ScheduleOnFailureWait)
	st := r.status()
	if got := st.History[0].Outcome; got != api.RunFailed {
		t.Errorf("outcome = %q, want failed", got)
	}
	if !st.Settled || !st.RetryAfter.IsZero() {
		t.Errorf("settled %v retry after %v, want settled with no retry", st.Settled, st.RetryAfter)
	}
	failed := r.kind(events.KindRunFailed)
	if len(failed) != 1 || !strings.Contains(failed[0].Message, "failed (exit 0; end event: error_max_turns)") {
		t.Errorf("run.failed = %+v, want one saying why", failed)
	}
	r.clock.Advance(10 * time.Minute)
	for i := 0; i < 5; i++ {
		r.ctrl.ReconcileOnce()
	}
	if n := len(r.status().History); n != 1 || liveCount(r.sessions()) != 0 {
		t.Fatalf("a settled firing ran again: %d records, sessions %v", n, summarize(r.sessions()))
	}
	// To the next due time: a later step would count the firing as missed.
	r.clock.Advance(23*time.Hour + 50*time.Minute)
	r.settle(t, "the next firing runs", func() bool { return len(r.status().History) == 2 })
}

// on_failure = freeze applies, and its event does not claim retries were used.
func TestRunThatStopsEarlyFreezes(t *testing.T) {
	r := earlyStopRig(t, "test-clock-early-freeze", api.ScheduleOnFailureFreeze)
	if !r.status().Frozen {
		t.Fatalf("status %+v, want the schedule frozen", r.status())
	}
	frozen := r.kind(events.KindScheduleFrozen)
	if len(frozen) != 1 || !strings.Contains(frozen[0].Message, "takes no retry") {
		t.Errorf("schedule.frozen = %+v, want one saying the firing takes no retry", frozen)
	}
}
