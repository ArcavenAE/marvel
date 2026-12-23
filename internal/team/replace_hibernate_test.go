package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A standing replacement under a hibernate starts no seat (marvel#1857, and
// HB-B in docs/design/fleet-hibernate.md: a hibernated team spawns nothing
// until wake).

// endedSuccessor hibernates a team with a standing replacement and ends the
// successor the way hibernate --end does.
func endedSuccessor(t *testing.T, ws string) (*replFixture, string) {
	t.Helper()
	f := newReplFixture(t, ws)
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	f.entry(pred, 2, "operator", true, f.clock.Now())
	succ := f.ws() + "/squad-" + testShiftRole + "-g1-2"
	if _, err := f.ctrl.Hibernate(f.teamKey, HibernateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.HibernateEnd(f.teamKey, succ); err != nil {
		t.Fatal(err)
	}
	return f, succ
}

func (f *replFixture) replacePass() {
	f.t.Helper()
	tm := f.team()
	f.ctrl.advanceReplacements(&tm)
}

func TestHibernateDoesNotRecreateASuccessor(t *testing.T) {
	f, _ := endedSuccessor(t, "hib-succ")
	f.replacePass()
	if len(f.created) != 0 {
		t.Fatalf("mark is %s, but the replacement pass started %v", f.team().Hibernate.State, sessionKeys(f.created))
	}
}

func TestHibernateHoldsTheReplacementAndWakeResumesIt(t *testing.T) {
	f, succ := endedSuccessor(t, "hib-hold")
	f.replacePass()
	if len(f.created) != 0 {
		t.Fatalf("started under the mark: %v", sessionKeys(f.created))
	}
	if n := len(f.team().Replacements); n != 1 {
		t.Fatalf("standing replacements under the mark = %d, want 1 held", n)
	}
	if err := f.ctrl.Wake(f.teamKey, WakeOptions{}); err != nil {
		t.Fatal(err)
	}
	f.replacePass()
	if got := sessionKeys(f.created); len(got) != 1 || got[0] != succ {
		t.Fatalf("after wake the replacement pass started %v, want %s", got, succ)
	}
}

// The successor is running but not ready, is asked with the rest, writes its
// handoff and is ended by the sign-off.
func TestHibernateSignOffDoesNotRecreateAnUnreadySuccessor(t *testing.T) {
	f := newReplFixture(t, "hib-signoff")
	if err := f.store.UpdateTeam(f.teamKey, func(l *api.Team) error {
		l.Roles[0].HealthCheck = &api.HealthCheck{Type: api.HealthCheckHeartbeat, Timeout: time.Hour, FailureThreshold: 3}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	f.entry(pred, 2, "operator", true, f.clock.Now())
	name := "squad-" + testShiftRole + "-g1-2"
	succ := f.ws() + "/" + name
	f.ready(succ)
	if _, err := f.ctrl.Hibernate(f.teamKey, HibernateOptions{}); err != nil {
		t.Fatal(err)
	}
	signOff := func() {
		tm := f.team()
		f.ctrl.advanceHibernate(&tm, f.clock.Now())
		f.ctrl.handoffProbes.wait()
	}
	f.clock.Advance(6 * time.Minute) // past the ask pause, inside the deadline
	signOff()                        // the ask
	writeHandoff(t, f.dir, name, "notes\nEND HANDOFF\n")
	for range 3 {
		f.clock.Advance(time.Second)
		signOff()
	}
	if _, err := f.store.GetSession(succ); err == nil {
		t.Fatalf("setup: the sign-off did not end %s", succ)
	}
	f.replacePass()
	if len(f.created) != 0 {
		t.Fatalf("mark is %s, but the replacement pass started %v", f.team().Hibernate.State, sessionKeys(f.created))
	}
}

// A waking team starts no worker's successor before a supervisor heartbeats.
func TestWakeHoldsAWorkerSuccessorForTheSupervisor(t *testing.T) {
	f, succ := endedSuccessor(t, "hib-order")
	if err := f.store.UpdateTeam(f.teamKey, func(l *api.Team) error {
		l.Roles = append(l.Roles, api.Role{Name: "supervisor", Replicas: 1, Runtime: api.Runtime{Name: "claude", Command: "claude"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.Wake(f.teamKey, WakeOptions{}); err != nil {
		t.Fatal(err)
	}
	f.replacePass()
	if len(f.created) != 0 {
		t.Fatalf("started %v before any supervisor heartbeat", sessionKeys(f.created))
	}
	f.clock.Advance(time.Second)
	seedSession(t, f.store, api.Session{
		Name: "squad-supervisor-g1-0", Workspace: f.ws(), Team: "squad", Role: "supervisor",
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now(), LastHeartbeat: f.clock.Now(),
	})
	f.replacePass()
	if got := sessionKeys(f.created); len(got) != 1 || got[0] != succ {
		t.Fatalf("after the supervisor heartbeat the pass started %v, want %s", got, succ)
	}
}
