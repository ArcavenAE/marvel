package api

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func done(from, to string, started, reset time.Time) *FailoverMove {
	return &FailoverMove{Workspace: "demo", Policy: "p", From: from, To: to, State: FailoverMoveDone, StartedAt: started, ResetAt: reset}
}

// A failover onward from a later account is a move away from the primary too,
// and stays one when the policy's list changes afterwards (design section 4).
func TestAnOnwardFailoverIsCountedAndAFailbackIsNot(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	s, p := movableStore(t)
	p.Accounts = []string{"one", "two", "three"}
	if err := s.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*FailoverMove{
		done("one", "two", now.Add(-3*time.Hour), now.Add(time.Hour)),
		done("two", "three", now.Add(-2*time.Hour), now.Add(time.Hour)),
		done("three", "one", now.Add(-time.Hour), now.Add(time.Hour)),
		done("two", "three", now.Add(-200*time.Hour), now.Add(-time.Hour)),
	} {
		if err := s.PutFailoverMove(m); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.FailoverStateFor(p).MovesInWindow; got != 2 {
		t.Errorf("moves in window = %d, want 2", got)
	}
	p.Accounts = []string{"three", "two", "one"}
	if err := s.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
	// A record written again keeps the direction it was first written with.
	if err := s.PutFailoverMove(done("two", "three", now.Add(-2*time.Hour), now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if got := s.FailoverStateFor(p).MovesInWindow; got != 2 {
		t.Errorf("after the list changed, moves in window = %d, want 2", got)
	}
}

// A record that cannot carry its safety history stops the open.
func TestADamagedMoveRecordStopsTheOpen(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	key := fmt.Sprintf("demo/p/%d", started.UnixNano())
	whole := map[string]string{
		"workspace": `"demo"`, "policy": `"p"`, "team": `"alpha"`, "from": `"gone-a"`, "to": `"gone-b"`, "direction": `"failover"`,
		"state": `"asking"`, "started_at": `"2026-01-01T00:00:00Z"`, "reset_at": `"2026-01-02T00:00:00Z"`,
	}
	body := func(without string) string {
		out := "{"
		for k, v := range whole {
			if k == without {
				continue
			}
			if len(out) > 1 {
				out += ","
			}
			out += `"` + k + `":` + v
		}
		return out + "}"
	}
	type rec struct {
		key, value string
		opens      bool
	}
	cases := map[string]rec{
		"null":              {key, "null", false},
		"empty object":      {key, "{}", false},
		"another key":       {"demo/q/1", body(""), false},
		"well formed":       {key, body(""), true},
		"failback no reset": {key, `{"workspace":"demo","policy":"p","team":"alpha","from":"two","to":"one","direction":"failback","state":"done","started_at":"2026-01-01T00:00:00Z"}`, true},
	}
	for _, field := range []string{"workspace", "policy", "team", "from", "to", "direction", "state", "started_at", "reset_at"} {
		cases["no "+field] = rec{key, body(field), false}
	}
	for name, tc := range cases {
		path := todaysStore(t)
		editStore(t, path, func(tx *bolt.Tx) error {
			b, err := tx.CreateBucketIfNotExists([]byte("failover_moves"))
			if err != nil {
				return err
			}
			return b.Put([]byte(tc.key), []byte(tc.value))
		})
		s := NewStore()
		err := s.OpenBolt(path)
		if (err == nil) != tc.opens {
			t.Errorf("%s: open error = %v, want opens = %v", name, err, tc.opens)
		}
		if err == nil {
			if name == "well formed" && s.FailoverMoveRefusal(s.ListFailovers()[0], "one", "two") == nil {
				t.Errorf("%s: an unknown state leaves the policy movable", name)
			}
			_ = s.CloseBolt()
		}
	}
}

// An open record blocks every policy over the roles it covers, whatever the
// policy that wrote it has become. A policy on other roles is free.
func TestAnOpenMoveBlocksEveryPolicyOverItsRoles(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]string{"running": FailoverMoveRunning, "fault": FailoverMoveFault} {
		s, p := applied(t, twoRoles+movePolicy)
		p.Roles = []string{"builder"}
		if err := s.PutFailover(&p); err != nil {
			t.Fatal(err)
		}
		if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: state, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		// The writing policy is then disabled and narrowed elsewhere.
		old := p
		old.Enabled, old.Roles = false, []string{"helper"}
		if err := s.PutFailover(&old); err != nil {
			t.Fatal(err)
		}
		q, other := p, p
		q.Name = "q"
		other.Name, other.Roles = "other", []string{"helper"}
		for _, f := range []*Failover{&q, &other} {
			if err := s.PutFailover(f); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.FailoverMoveRefusal(q, "one", "two"); err == nil {
			t.Errorf("%s: a policy over the same role may move", name)
		}
		if st := s.FailoverStateFor(q); !st.Busy && st.Fault == "" {
			t.Errorf("%s: state = %+v, want busy or a fault", name, st)
		}
		if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "q", From: "one", To: "two", State: FailoverMoveRunning, StartedAt: time.Now().Add(time.Second), ResetAt: time.Now().Add(time.Hour)}); err == nil {
			t.Errorf("%s: a second move over the role was stored", name)
		}
		allowed(t, s, other, "one", "two")
	}
}

func TestAMoveFromAnAccountToItselfIsRefused(t *testing.T) {
	t.Parallel()
	s, p := movableStore(t)
	refused(t, s, p, "one", "one", "same account")
}

// Another policy's override over a role in scope decides what that role spawns
// with, so the move is refused and says which policy to clear.
func TestAnotherPolicysOverrideOverTheScopeRefusesTheMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role    string
		refused bool
	}{{"builder", true}, {"helper", false}} {
		s, p := applied(t, twoRoles+movePolicy)
		p.Roles = []string{"builder"}
		if err := s.PutFailover(&p); err != nil {
			t.Fatal(err)
		}
		if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: "a-old", Team: "alpha", Roles: []string{tc.role}, From: "one", To: "three"}); err != nil {
			t.Fatal(err)
		}
		if tc.refused {
			refused(t, s, p, "one", "two", "a-old")
		} else {
			allowed(t, s, p, "one", "two")
		}
	}
}

func TestARunningRecordDoesNotReplaceAFaultedOne(t *testing.T) {
	t.Parallel()
	s, _ := movableStore(t)
	m := FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: FailoverMoveFault, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour)}
	if err := s.PutFailoverMove(&m); err != nil {
		t.Fatal(err)
	}
	m.State = FailoverMoveRunning
	if err := s.PutFailoverMove(&m); err == nil {
		t.Error("a running record replaced a faulted one, want a refusal")
	}
	if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State != FailoverMoveFault {
		t.Errorf("records = %+v, want the fault as it was", got)
	}
}

func TestAnEmptyScopeIsRefused(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	editTeam(t, s, func(tm *Team) { tm.Roles = nil })
	refused(t, s, p, "one", "two", "no role")
}

// The rows ListFailoverMoves returns are the caller's own: writing to one
// changes neither what the store refuses nor what it has on disk.
func TestAListedMoveIsACopyOfTheStoredOne(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatalf("open: %v", err)
	}
	m, err := ParseManifestBytes([]byte(twoRoles + movePolicy))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	p := s.ListFailovers()[0]
	p.Roles = []string{"builder"}
	q := p
	q.Name = "q"
	for _, f := range []*Failover{&p, &q} {
		if err := s.PutFailover(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: FailoverMoveRunning, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	s.ListFailoverMoves()[0].Roles[0] = "helper"

	if got := s.ListFailoverMoves()[0].Roles; !slices.Equal(got, []string{"builder"}) {
		t.Errorf("a fresh list has roles %v, want [builder]", got)
	}
	if st := s.FailoverStateFor(q); !st.Busy {
		t.Errorf("state of the other policy over builder = %+v, want busy", st)
	}
	if err := s.FailoverMoveRefusal(q, "one", "two"); err == nil {
		t.Error("another policy over builder may move")
	}
	// Ending a fault writes the stored record out again, so a list that shared
	// its roles would put the caller's write on disk.
	stored := s.ListFailoverMoves()[0]
	stored.State = FailoverMoveFault
	if err := s.PutFailoverMove(&stored); err != nil {
		t.Fatal(err)
	}
	s.ListFailoverMoves()[0].Roles[0] = "helper"
	if ended, err := s.EndFailoverFault("demo", "p"); err != nil || !ended {
		t.Fatalf("end the fault: %v, %v", ended, err)
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	reopened := NewStore()
	if err := reopened.OpenBolt(path); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.CloseBolt() }()
	if got := reopened.ListFailoverMoves(); len(got) != 1 || !slices.Equal(got[0].Roles, []string{"builder"}) {
		t.Errorf("moves after a reopen = %+v, want one over builder", got)
	}
}

// A running record replaces only a running one, so a finished move is not
// opened again under its own key.
func TestARunningRecordReplacesOnlyARunningOne(t *testing.T) {
	t.Parallel()
	for _, state := range []string{FailoverMoveDone, FailoverMoveStopped, FailoverMoveRunning} {
		s, _ := applied(t, movable+movePolicy)
		m := FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: state, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour)}
		if err := s.PutFailoverMove(&m); err != nil {
			t.Fatal(err)
		}
		again := m
		again.State, again.Detail = FailoverMoveRunning, "again"
		err := s.PutFailoverMove(&again)
		got := s.ListFailoverMoves()
		if state == FailoverMoveRunning {
			if err != nil || len(got) != 1 || got[0].Detail != "again" {
				t.Errorf("running over running: err = %v, moves = %+v, want it replaced", err, got)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: a running record replaced it", state)
		}
		if len(got) != 1 || got[0].State != state || got[0].Detail != "" {
			t.Errorf("%s: moves = %+v, want the stored record unchanged", state, got)
		}
	}
}
