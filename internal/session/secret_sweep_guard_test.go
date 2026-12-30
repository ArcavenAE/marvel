package session

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime"
)

// I-872 S7 residual (ArcavenAE/marvel#1663, aae-orc-n0sjw): after a downgrade
// across S1 and an upgrade, a live seat that takes its token by file can carry
// no recorded TokenPath, while its 32-hex file sits in the secrets directory.
// The start-up sweep reads that file as unrecorded and removes it, and the seat's
// next beat is refused. The sweep must leave every pattern file alone while any
// session whose state counts as alive has no recorded token path.

// aliveWithoutTokenPath puts one session in the given state on record with no
// TokenPath, as a seat would be after the downgrade.
func aliveWithoutTokenPath(t *testing.T, mgr *Manager, state api.SessionState) {
	t.Helper()
	sess := seat("plain", "claude")
	sess.Name = "squad-plain-g8-0"
	sess.State, sess.PaneID = state, "%8"
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
}

func TestTheSweepLeavesAnUnrecordedFileWhileAnAliveSeatHasNoRecordedTokenPath(t *testing.T) {
	for _, state := range []api.SessionState{api.SessionRunning, api.SessionPending, api.SessionCrashLoopBackOff} {
		t.Run(string(state), func(t *testing.T) {
			mgr, dir := sweepManagerNoRecords(t)
			aliveWithoutTokenPath(t, mgr, state)
			file := sweepFile(t, dir, sweepA)

			n := mgr.SweepSecretFiles()

			if !exists(file) {
				t.Errorf("the file %s was removed while a %s seat has no recorded token path", file, state)
			}
			if n != 0 {
				t.Errorf("the sweep reports %d removals, want 0 while a %s seat has no recorded token path", n, state)
			}
		})
	}
}

func TestTheSweepLeavesEveryUnrecordedFileWhenOneAliveSeatAmongSeveralHasNoRecordedTokenPath(t *testing.T) {
	mgr, dir := sweepManager(t)
	// sweepManager's anchor session is running; give it a recorded path so the
	// one seat without a path is the one that holds the sweep back.
	anchored := sweepFile(t, dir, sweepB)
	updateStored(t, mgr, mgr.store.ListSessions()[0].Key(), func(s *api.Session) { s.TokenPath = anchored })
	aliveWithoutTokenPath(t, mgr, api.SessionRunning)
	orphanA := sweepFile(t, dir, sweepA)
	orphanC := sweepFile(t, dir, sweepC)

	mgr.SweepSecretFiles()

	for _, f := range []string{orphanA, orphanC, anchored} {
		if !exists(f) {
			t.Errorf("the file %s was removed while one alive seat has no recorded token path", f)
		}
	}
}

// captureLog sends the standard logger to a buffer until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// A live seat marked legacy-path, with no recorded TokenPath (its file is the
// recorded legacy one), holds the whole sweep for as long as it lives. The
// director's ruling on n0sjw pins this: the sweep is skipped, and the log line
// tells "held by legacy seats" from "held by a record that lost its path".
func TestALiveLegacyPathSeatHoldsTheSweepAndTheLogNamesIt(t *testing.T) {
	mgr, dir := sweepManagerNoRecords(t)
	aliveWithoutTokenPath(t, mgr, api.SessionRunning)
	updateStored(t, mgr, mgr.store.ListSessions()[0].Key(), func(s *api.Session) { s.LegacyPath = legacyMarked })
	file := sweepFile(t, dir, sweepA)
	buf := captureLog(t)

	n := mgr.SweepSecretFiles()

	if !exists(file) || n != 0 {
		t.Errorf("a live legacy-path seat did not hold the sweep: file present %v, removals %d", exists(file), n)
	}
	if want := "held by live by-file seats with no recorded token path (other 0) or carrying a legacy mark (legacy-path 1, legacy-path-unknown 0, legacy-path-unconfirmed 0)"; !strings.Contains(buf.String(), want) {
		t.Errorf("the log does not say %q; it reads %q", want, buf.String())
	}
}

func TestARecordThatLostItsPathIsNamedAsOtherInTheHoldLog(t *testing.T) {
	mgr, dir := sweepManagerNoRecords(t)
	aliveWithoutTokenPath(t, mgr, api.SessionRunning)
	sweepFile(t, dir, sweepA)
	buf := captureLog(t)

	mgr.SweepSecretFiles()

	if want := "held by live by-file seats with no recorded token path (other 1) or carrying a legacy mark (legacy-path 0, legacy-path-unknown 0, legacy-path-unconfirmed 0)"; !strings.Contains(buf.String(), want) {
		t.Errorf("the log does not say %q; it reads %q", want, buf.String())
	}
}

// envOnlyAdapter delivers the token by environment, so a seat on it owns no token
// file for the sweep to remove.
type envOnlyAdapter struct{ runtime.Generic }

func (*envOnlyAdapter) Name() string              { return "envonly" }
func (*envOnlyAdapter) DeliversTokenByFile() bool { return false }

// Green controls: each passes before the guard and must keep passing with it.

func TestAnEndedSeatWithNoRecordedTokenPathDoesNotHoldTheSweep(t *testing.T) {
	for _, state := range []api.SessionState{api.SessionSucceeded, api.SessionFailed, api.SessionCrashed} {
		t.Run(string(state), func(t *testing.T) {
			mgr, dir := sweepManagerNoRecords(t)
			aliveWithoutTokenPath(t, mgr, state)
			file := sweepFile(t, dir, sweepA)

			if n := mgr.SweepSecretFiles(); n != 1 || exists(file) {
				t.Errorf("an ended seat held the sweep: removals %d, file present %v", n, exists(file))
			}
		})
	}
}

func TestARecordedTokenPathDoesNotHoldTheSweepAndAnOrphanGoes(t *testing.T) {
	mgr, dir := sweepManager(t)
	orphan := sweepFile(t, dir, sweepA)

	if n := mgr.SweepSecretFiles(); n != 1 || exists(orphan) {
		t.Errorf("an alive seat with a recorded path held the sweep: removals %d, orphan present %v", n, exists(orphan))
	}
}

func TestASeatThatTakesItsTokenByEnvironmentDoesNotHoldTheSweep(t *testing.T) {
	mgr, dir := sweepManagerNoRecords(t)
	mgr.adapters.Register(&envOnlyAdapter{})
	sess := seat("plain", "claude")
	sess.Name = "squad-plain-g7-0"
	sess.Runtime.Name = "envonly"
	sess.State, sess.PaneID = api.SessionRunning, "%7"
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	file := sweepFile(t, dir, sweepA)

	if n := mgr.SweepSecretFiles(); n != 1 || exists(file) {
		t.Errorf("a seat with no token file held the sweep: removals %d, file present %v", n, exists(file))
	}
}

// Every non-empty LegacyPath counts on the legacy side of the hold log, and the
// line names each mark with its count (director ruling on aae-orc-n0sjw).
func TestTheHoldLogCountsEachLegacyMarkOnItsOwn(t *testing.T) {
	for _, tc := range []struct{ mark, want string }{
		{"legacy-path-unknown", "held by live by-file seats with no recorded token path (other 0) or carrying a legacy mark (legacy-path 0, legacy-path-unknown 1, legacy-path-unconfirmed 0)"},
		{"legacy-path-unconfirmed", "held by live by-file seats with no recorded token path (other 0) or carrying a legacy mark (legacy-path 0, legacy-path-unknown 0, legacy-path-unconfirmed 1)"},
	} {
		t.Run(tc.mark, func(t *testing.T) {
			mgr, dir := sweepManagerNoRecords(t)
			aliveWithoutTokenPath(t, mgr, api.SessionRunning)
			updateStored(t, mgr, mgr.store.ListSessions()[0].Key(), func(s *api.Session) { s.LegacyPath = tc.mark })
			file := sweepFile(t, dir, sweepA)
			buf := captureLog(t)

			n := mgr.SweepSecretFiles()

			if !exists(file) || n != 0 {
				t.Errorf("a live %s seat did not hold the sweep: file present %v, removals %d", tc.mark, exists(file), n)
			}
			if want := tc.want; !strings.Contains(buf.String(), want) {
				t.Errorf("the log does not say %q; it reads %q", want, buf.String())
			}
		})
	}
}

// Two starts. On the first start the sweep is held (the seat has no recorded
// token path), then adopt runs the restore pass, whose markLegacy records the
// key-derived paths and marks the seat legacy-path. On the second start the
// record names a token path, but the pane still holds its own 32-hex file that no
// record names, so the sweep must still be held and leave it. A one-start test
// let this through (marvel#1664 review).
func TestTheHoldSurvivesTheRestartThatMarkedTheSeat(t *testing.T) {
	mgr, dir := sweepManagerNoRecords(t)
	legacyDirs(t, mgr)
	sess := legacySeat(t, mgr, "")
	key := sess.Key()
	panes := sweepFile(t, dir, sweepA)

	if n := mgr.SweepSecretFiles(); n != 0 || !exists(panes) {
		t.Errorf("first start: removals %d, the pane's file present %v, want the sweep held", n, exists(panes))
	}
	// Put the file back, so the second start is judged on its own whatever the
	// first did.
	panes = sweepFile(t, dir, sweepA)
	mgr.restoreSecretFilesFor(storedOf(t, mgr, key))
	marked := storedOf(t, mgr, key)
	if marked.LegacyPath != markLegacy || marked.TokenPath == "" {
		t.Fatalf("after adopt the record has mark %q and token path %q, want the seat marked legacy-path with a recorded path", marked.LegacyPath, marked.TokenPath)
	}

	n := mgr.SweepSecretFiles()

	if n != 0 || !exists(panes) {
		t.Errorf("second start: removals %d, the pane's file present %v; the marked seat's file was swept", n, exists(panes))
	}
}

// The hold counts a session that counts as alive, takes its token by file, and
// has an empty TokenPath or a non-empty LegacyPath, whatever its TokenPath
// (director ruling on aae-orc-n0sjw).
func TestAnAliveSeatWithALegacyMarkHoldsTheSweepWhateverItsTokenPath(t *testing.T) {
	for _, mark := range []string{markLegacy, markUnknown, markUnconfirmed} {
		t.Run(mark, func(t *testing.T) {
			mgr, dir := sweepManagerNoRecords(t)
			aliveWithoutTokenPath(t, mgr, api.SessionRunning)
			recorded := filepath.Join(dir, ".recorded-by-key")
			updateStored(t, mgr, mgr.store.ListSessions()[0].Key(), func(s *api.Session) {
				s.LegacyPath, s.TokenPath = mark, recorded
			})
			file := sweepFile(t, dir, sweepA)

			if n := mgr.SweepSecretFiles(); n != 0 || !exists(file) {
				t.Errorf("a live %s seat with a recorded token path did not hold the sweep: removals %d, file present %v", mark, n, exists(file))
			}
		})
	}
}
