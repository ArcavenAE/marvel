package api

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Cases beside failover_move_safe_test.go: what a start and a clear must not
// do to each other, to the disk, or to another policy or seat.

func putOverride(t *testing.T, s *Store, policy string) {
	t.Helper()
	if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: policy, Team: "alpha", From: "one", To: "two"}); err != nil {
		t.Fatal(err)
	}
}

// onDisk is a store with a file under it, and a func that reads the file again
// into a new store.
func onDisk(t *testing.T) (*Store, Failover, func() *Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifestBytes([]byte(movable + movePolicy))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatal(err)
	}
	return s, s.ListFailovers()[0], func() *Store {
		if err := s.CloseBolt(); err != nil {
			t.Fatal(err)
		}
		again := NewStore()
		if err := again.OpenBolt(path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = again.CloseBolt() })
		return again
	}
}

// A clear puts the scope back on one, and a start from two needs it on two. So
// one of them is refused, whichever comes first. If either reads under one lock
// and writes under another, both can succeed.
func TestAStartAndAClearNeverBothSucceed(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+threeAccountPolicy)
	both, neither := 0, 0
	for i := range 3000 {
		putOverride(t, s, "p")
		m := aMove(FailoverMoveRunning)
		m.From, m.To = "two", "three"
		m.StartedAt = m.StartedAt.Add(time.Duration(i) * time.Second)
		var begun, cleared error
		var wg sync.WaitGroup
		gate := make(chan struct{})
		wg.Add(2)
		go func() { defer wg.Done(); <-gate; begun = s.BeginFailoverMove(p, &m) }()
		go func() { defer wg.Done(); <-gate; _, _, cleared = s.ClearFailover("demo", "p") }()
		close(gate)
		wg.Wait()
		switch {
		case begun == nil && cleared == nil:
			both++
		case begun != nil && cleared != nil:
			neither++
		}
		s.mu.Lock()
		clear(s.failoverMoves)
		s.mu.Unlock()
	}
	if both != 0 || neither != 0 {
		t.Errorf("of 3000 pairs, both succeeded %d times and neither %d times, want 0 and 0", both, neither)
	}
}

// The running record is on disk when the start returns, so a daemon that stops
// during a move finds it.
func TestAStartedMoveIsOnDisk(t *testing.T) {
	t.Parallel()
	s, p, reopen := onDisk(t)
	m := aMove(FailoverMoveRunning)
	if err := s.BeginFailoverMove(p, &m); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if got := reopen().ListFailoverMoves(); len(got) != 1 || got[0].State != FailoverMoveRunning || got[0].From != "one" || got[0].To != "two" {
		t.Errorf("records after a reopen = %+v, want one running from one to two", got)
	}
}

func TestAClearIsOnDisk(t *testing.T) {
	t.Parallel()
	s, _, reopen := onDisk(t)
	putOverride(t, s, "p")
	m := aMove(FailoverMoveFault)
	if err := s.PutFailoverMove(&m); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClearFailover("demo", "p"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	again := reopen()
	if got := again.ListFailoverOverrides(); len(got) != 0 {
		t.Errorf("overrides after a reopen = %+v, want none", got)
	}
	if got := again.ListFailoverMoves(); len(got) != 1 || got[0].State != FailoverMoveStopped {
		t.Errorf("records after a reopen = %+v, want the fault stopped", got)
	}
}

// A write that fails is an error, and the store does not say it happened.
func TestAFailedWriteStartsAndClearsNothing(t *testing.T) {
	t.Parallel()
	t.Run("start", func(t *testing.T) {
		s, p, _ := onDisk(t)
		if err := s.bolt.Close(); err != nil {
			t.Fatal(err)
		}
		m := aMove(FailoverMoveRunning)
		if err := s.BeginFailoverMove(p, &m); err == nil {
			t.Error("begin succeeded over a closed file")
		}
		if got := s.ListFailoverMoves(); len(got) != 0 {
			t.Errorf("records = %+v, want none", got)
		}
	})
	t.Run("clear", func(t *testing.T) {
		s, _, _ := onDisk(t)
		putOverride(t, s, "p")
		if err := s.bolt.Close(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.ClearFailover("demo", "p"); err == nil {
			t.Error("clear succeeded over a closed file")
		}
		if got := s.ListFailoverOverrides(); len(got) != 1 {
			t.Errorf("overrides = %+v, want the one there was", got)
		}
	})
}

// What is stored is a running record of the policy and the roles judged,
// whatever the caller's record says. Refusing the call is as good.
func TestAStartStoresOnlyWhatItJudged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Failover, *FailoverMove){
		"another policy": func(_ *Failover, m *FailoverMove) { m.Policy = "q" },
		"another workspace": func(_ *Failover, m *FailoverMove) {
			m.Workspace = "prod"
			m.Team, m.Direction = "alpha", FailoverDirectionFailover
		},
		"a finished state": func(_ *Failover, m *FailoverMove) { m.State = FailoverMoveDone },
		"another team":     func(_ *Failover, m *FailoverMove) { m.Team = "beta" },
		"another role": func(p *Failover, m *FailoverMove) {
			p.Roles = []string{"builder"}
			m.Team, m.Roles = "alpha", []string{"helper"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, p := applied(t, twoRoles+movePolicy)
			q := p
			q.Name = "q"
			if err := s.PutFailover(&q); err != nil {
				t.Fatal(err)
			}
			m := aMove(FailoverMoveRunning)
			change(&p, &m)
			err := s.BeginFailoverMove(p, &m)
			got := s.ListFailoverMoves()
			if err != nil {
				if len(got) != 0 {
					t.Errorf("refused (%v) and stored %+v", err, got)
				}
				return
			}
			if len(got) != 1 || got[0].Workspace != "demo" || got[0].Policy != "p" || got[0].State != FailoverMoveRunning ||
				got[0].Team != p.Team || !slices.Equal(got[0].Roles, p.Roles) {
				t.Errorf("stored %+v, want one running record of demo/p over builder", got)
			}
		})
	}
}

// The same start asked twice begins once.
func TestTheSameStartTwiceBeginsOnce(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	m := aMove(FailoverMoveRunning)
	if err := s.BeginFailoverMove(p, &m); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := s.BeginFailoverMove(p, &m); err == nil {
		t.Error("the same start began again")
	}
}

// The account the scope is on comes from the stored policy and its own
// override, not from the policy handed in or another policy's override.
func TestTheScopesAccountIsReadFromTheStore(t *testing.T) {
	t.Parallel()
	t.Run("the caller's account order", func(t *testing.T) {
		s, p := applied(t, movable+threeAccountPolicy)
		p.Accounts = []string{"two", "one", "three"}
		refused(t, s, p, "two", "three", "on one")
		allowed(t, s, p, "one", "three")
	})
	t.Run("another policy's override", func(t *testing.T) {
		s, p := applied(t, movable+threeAccountPolicy)
		if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: "q", Team: "beta", From: "one", To: "two"}); err != nil {
			t.Fatal(err)
		}
		refused(t, s, p, "two", "three", "on one")
		allowed(t, s, p, "one", "three")
	})
}

// Only a running seat of a role in the move says the move changes nothing.
func TestAHomeOutsideTheMoveDoesNotStopIt(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Session){
		"another role":       func(x *Session) { x.Role = "helper" },
		"another team":       func(x *Session) { x.Team = "beta" },
		"another workspace":  func(x *Session) { x.Workspace = "prod" },
		"a seat that ended":  func(x *Session) { x.State = SessionFailed },
		"no home recorded":   func(x *Session) { x.HomeSource, x.HomePath = "", "" },
		"the home it leaves": func(x *Session) { x.HomePath = "/logins/one" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, p := applied(t, twoRoles+movePolicy)
			p.Roles = []string{"builder"}
			seat := &Session{Workspace: "demo", Team: "alpha", Role: "builder", Name: "x-g1-0", State: SessionRunning, CreatedAt: time.Now().UTC()}
			if err := seat.SetHome(HomeFromRole, "/logins/two"); err != nil {
				t.Fatal(err)
			}
			change(seat)
			if err := s.CreateSession(seat); err != nil {
				t.Fatal(err)
			}
			allowed(t, s, p, "one", "two")
		})
	}
}

// A clear says which of the two there was, and touches no other policy.
func TestAClearSaysWhatThereWasAndLeavesOthers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		override, fault bool
	}{{"neither", false, false}, {"override", true, false}, {"fault", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p := applied(t, movable+movePolicy)
			other := p
			other.Name, other.Team = "q", "beta"
			if err := s.PutFailover(&other); err != nil {
				t.Fatal(err)
			}
			putOverride(t, s, "q")
			for _, pol := range []string{"q", "p"} {
				if pol == "p" && !tc.fault {
					continue
				}
				m := aMove(FailoverMoveFault)
				m.Policy, m.Team = pol, map[string]string{"q": "beta", "p": "alpha"}[pol]
				if err := s.PutFailoverMove(&m); err != nil {
					t.Fatal(err)
				}
			}
			if tc.override {
				putOverride(t, s, "p")
			}

			removed, fault, err := s.ClearFailover("demo", "p")
			override := removed != nil

			if err != nil || override != tc.override || fault != tc.fault {
				t.Errorf("clear = override %v, fault %v, err %v, want %v, %v and no error", override, fault, err, tc.override, tc.fault)
			}
			if got := s.ListFailoverOverrides(); len(got) != 1 || got[0].Policy != "q" {
				t.Errorf("overrides = %+v, want the other policy's", got)
			}
			if st := s.FailoverStateFor(other); st.Fault == "" {
				t.Error("the other policy's fault was ended")
			}
		})
	}
}

// Another policy's running move does not stop a clear, and an unknown state
// does, with nothing changed.
func TestAClearIsStoppedByItsOwnRecordsOnly(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	other := p
	other.Name, other.Team = "q", "beta"
	if err := s.PutFailover(&other); err != nil {
		t.Fatal(err)
	}
	m := aMove(FailoverMoveRunning)
	m.Policy = "q"
	if err := s.PutFailoverMove(&m); err != nil {
		t.Fatal(err)
	}
	putOverride(t, s, "p")
	if was, _, err := s.ClearFailover("demo", "p"); err != nil || was == nil {
		t.Errorf("clear beside another policy's move = %+v, %v, want the override removed", was, err)
	}

	putOverride(t, s, "p")
	unknown := aMove("paused")
	unknown.Team, unknown.Direction = "alpha", FailoverDirectionFailover
	s.failoverMoves[unknown.Key()] = &unknown
	if _, _, err := s.ClearFailover("demo", "p"); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("clear over an unknown state: err = %v, want a refusal saying paused", err)
	}
	if got := s.ListFailoverOverrides(); len(got) != 1 {
		t.Errorf("overrides = %+v, want the one there was", got)
	}
}

// A record in an unknown state keeps its own place only: a running move of the
// same policy can still be ended.
func TestARunningMoveEndsBesideAnUnknownRecord(t *testing.T) {
	t.Parallel()
	s, _ := applied(t, movable+movePolicy)
	m := aMove(FailoverMoveRunning)
	if err := s.PutFailoverMove(&m); err != nil {
		t.Fatal(err)
	}
	unknown := aMove("paused")
	unknown.StartedAt = m.StartedAt.Add(-time.Hour)
	unknown.Team, unknown.Direction = "alpha", FailoverDirectionFailover
	s.failoverMoves[unknown.Key()] = &unknown
	m.State = FailoverMoveStopped
	if err := s.PutFailoverMove(&m); err != nil {
		t.Errorf("the running move could not be stopped: %v", err)
	}
}

// A stored record keeps its roles when the caller changes the slice it passed.
func TestAStoredMoveDoesNotShareTheCallersRoles(t *testing.T) {
	t.Parallel()
	for name, store := range map[string]func(*Store, Failover, *FailoverMove) error{
		"put":   func(s *Store, _ Failover, m *FailoverMove) error { return s.PutFailoverMove(m) },
		"begin": func(s *Store, p Failover, m *FailoverMove) error { return s.BeginFailoverMove(p, m) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, p := applied(t, twoRoles+movePolicy)
			p.Roles = []string{"builder"}
			m := aMove(FailoverMoveRunning)
			m.Team, m.Roles = "alpha", p.Roles
			if err := store(s, p, &m); err != nil {
				t.Fatal(err)
			}
			p.Roles[0] = "helper"
			if got := s.ListFailoverMoves(); len(got) != 1 || !slices.Equal(got[0].Roles, []string{"builder"}) {
				t.Errorf("records = %+v, want one over builder", got)
			}
		})
	}
}
