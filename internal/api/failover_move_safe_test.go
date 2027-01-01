package api

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// What makes a move safe to judge before anything can start one (aae-orc-4kpzt,
// part 3a).

const threeAccountPolicy = `failovers:
- name: p
  scope: {team: alpha}
  accounts: [one, two, three]
  action: relogin
  mode: enabled
`

func aMove(state string) FailoverMove {
	now := time.Now().UTC()
	return FailoverMove{
		Workspace: "demo", Policy: "p", From: "one", To: "two", State: state,
		StartedAt: now, ResetAt: now.Add(time.Hour),
	}
}

func TestAMoveFromAnAccountTheScopeIsNotOnIsRefused(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+threeAccountPolicy)
	// With no override the scope is on the primary.
	refused(t, s, p, "two", "three", "on one")
	if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: "p", Team: "alpha", From: "one", To: "two"}); err != nil {
		t.Fatal(err)
	}
	refused(t, s, p, "one", "three", "on two")
	allowed(t, s, p, "two", "three")
}

// A definition's env reaches a seat and not the role's runtime env, so the
// home a running seat recorded is what shows it.
func TestAMoveOntoTheHomeARunningSeatRecordsChangesNothing(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	seat := &Session{Workspace: "demo", Team: "alpha", Role: "builder", Name: "builder-g1-0", State: SessionRunning, CreatedAt: time.Now().UTC()}
	if err := seat.SetHome(HomeFromRole, "/logins/two/"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(seat); err != nil {
		t.Fatal(err)
	}
	refused(t, s, p, "one", "two", "changes nothing")
}

func TestAMoveIsJudgedBeforeItsRunningRecordIsWritten(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	p.Mode = FailoverModeDryRun
	m := aMove(FailoverMoveRunning)
	if err := s.BeginFailoverMove(p, &m); err == nil || !strings.Contains(err.Error(), "dry-run") {
		t.Errorf("begin under dry-run: err = %v, want a refusal saying dry-run", err)
	}
	if got := s.ListFailoverMoves(); len(got) != 0 {
		t.Errorf("records = %+v, want none after a refused begin", got)
	}
}

func TestTwoStartsOfOneScopeGiveOneRunningRecord(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	const starts = 8
	var wg sync.WaitGroup
	errs := make([]error, starts)
	gate := make(chan struct{})
	for i := range starts {
		m := aMove(FailoverMoveRunning)
		m.StartedAt = m.StartedAt.Add(time.Duration(i) * time.Millisecond)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			errs[i] = s.BeginFailoverMove(p, &m)
		}()
	}
	close(gate)
	wg.Wait()
	began := 0
	for _, err := range errs {
		if err == nil {
			began++
		}
	}
	if began != 1 {
		t.Errorf("%d of %d starts began, want 1", began, starts)
	}
	if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State != FailoverMoveRunning {
		t.Errorf("records = %+v, want one running", got)
	}
}

func TestClearDoesNotRemoveTheOverrideOfARunningMove(t *testing.T) {
	t.Parallel()
	s, _ := applied(t, movable+movePolicy)
	if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: "p", Team: "alpha", From: "one", To: "two"}); err != nil {
		t.Fatal(err)
	}
	m := aMove(FailoverMoveRunning)
	if err := s.PutFailoverMove(&m); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClearFailover("demo", "p"); err == nil || !strings.Contains(err.Error(), "running") {
		t.Errorf("clear during a move: err = %v, want a refusal saying running", err)
	}
	if got := s.ListFailoverOverrides(); len(got) != 1 {
		t.Errorf("overrides = %+v, want the one there was", got)
	}
}

func TestClearRemovesTheOverrideAndEndsTheFaultInOneCall(t *testing.T) {
	t.Parallel()
	s, _ := applied(t, movable+movePolicy)
	if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: "p", Team: "alpha", From: "one", To: "two"}); err != nil {
		t.Fatal(err)
	}
	m := aMove(FailoverMoveFault)
	if err := s.PutFailoverMove(&m); err != nil {
		t.Fatal(err)
	}
	was, ended, err := s.ClearFailover("demo", "p")
	if err != nil || !was || !ended {
		t.Errorf("clear = override %v, fault %v, err %v, want both and no error", was, ended, err)
	}
	if got := s.ListFailoverOverrides(); len(got) != 0 {
		t.Errorf("overrides = %+v, want none", got)
	}
	if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State != FailoverMoveStopped {
		t.Errorf("records = %+v, want the fault stopped", got)
	}
}

// A newer release may have the move of an unknown state running, so no
// record replaces it.
func TestAnEndedRecordDoesNotReplaceAnUnknownOne(t *testing.T) {
	t.Parallel()
	for _, state := range []string{FailoverMoveDone, FailoverMoveStopped, FailoverMoveFault} {
		s, _ := applied(t, movable+movePolicy)
		unknown := aMove("paused")
		unknown.Team, unknown.Direction = "alpha", FailoverDirectionFailover
		s.failoverMoves[unknown.Key()] = &unknown
		m := unknown
		m.State = state
		if err := s.PutFailoverMove(&m); err == nil {
			t.Errorf("%s replaced a record in state paused, want a refusal", state)
		}
		if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State != "paused" {
			t.Errorf("%s: records = %+v, want the unknown one as it was", state, got)
		}
	}
}

func TestAMoveWithRolesAndNoTeamIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := applied(t, twoRoles+movePolicy)
	m := aMove(FailoverMoveRunning)
	m.Roles = []string{"helper"}
	if err := s.PutFailoverMove(&m); err == nil {
		t.Errorf("a record with roles and no team was stored as %+v, want a refusal", s.ListFailoverMoves())
	}
}

// The cooldown runs between any two moves, so a move back starts it again.
// This passes before part 3a; it pins the rule for the executor.
func TestAFailbackSetsTheCooldownClock(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	back := aMove(FailoverMoveDone)
	back.From, back.To, back.ResetAt = "two", "one", time.Time{}
	if err := s.PutFailoverMove(&back); err != nil {
		t.Fatal(err)
	}
	if got := s.ListFailoverMoves(); len(got) != 1 || got[0].Direction != FailoverDirectionFailback {
		t.Fatalf("records = %+v, want one failback", got)
	}
	if st := s.FailoverStateFor(p); !st.LastMoveAt.Equal(back.StartedAt) {
		t.Errorf("last move at %v, want %v", st.LastMoveAt, back.StartedAt)
	}
}

// One seat of a role already on the target is enough to refuse: the move was
// not expected to find it there, and refusing is the less active answer.
func TestAMoveOverARoleWithOneSeatAlreadyOnTheTargetIsRefused(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	for name, dir := range map[string]string{"builder-g1-0": "/logins/one", "builder-g1-1": "/logins/two"} {
		seat := &Session{Workspace: "demo", Team: "alpha", Role: "builder", Name: name, State: SessionRunning, CreatedAt: time.Now().UTC()}
		if err := seat.SetHome(HomeFromRole, dir); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateSession(seat); err != nil {
			t.Fatal(err)
		}
	}
	refused(t, s, p, "one", "two", "changes nothing")
}
