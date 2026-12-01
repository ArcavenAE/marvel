package session

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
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
