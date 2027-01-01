package api

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Cases beside failover_move_test.go: what a move refusal must not let through,
// what it must not stop, and what a stored record means later.

// applied is the store and the first policy of a manifest.
func applied(t *testing.T, manifest string) (*Store, Failover) {
	t.Helper()
	m, err := ParseManifestBytes([]byte(manifest))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	s := NewStore()
	if err := m.Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return s, s.ListFailovers()[0]
}

// twoRoles is movable with a second role, like the first.
const twoRoles = movable + `  - name: helper
    replicas: 0
    runtime: {image: claude, command: sleep}
    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}
`

func refused(t *testing.T, s *Store, p Failover, from, to, want string) {
	t.Helper()
	if err := s.FailoverMoveRefusal(p, from, to); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s to %s: err = %v, want a refusal saying %q", from, to, err, want)
	}
}

func allowed(t *testing.T, s *Store, p Failover, from, to string) {
	t.Helper()
	if err := s.FailoverMoveRefusal(p, from, to); err != nil {
		t.Errorf("%s to %s: refused, want it allowed: %v", from, to, err)
	}
}

func editTeam(t *testing.T, s *Store, fn func(*Team)) {
	t.Helper()
	if err := s.UpdateTeam("demo/alpha", func(live *Team) error { fn(live); return nil }); err != nil {
		t.Fatal(err)
	}
}

// Off by default: only the exact values enabled and relogin may move.
func TestAMoveNeedsTheExactModeAndActionAndAStoredPolicy(t *testing.T) {
	t.Parallel()
	for name, fn := range map[string]func(*Failover){
		"mode unset":      func(p *Failover) { p.Mode = "" },
		"mode unknown":    func(p *Failover) { p.Mode = "on" },
		"action unset":    func(p *Failover) { p.Action = "" },
		"action unknown":  func(p *Failover) { p.Action = "other" },
		"not stored":      func(p *Failover) { p.Name = "gone" },
		"team not stored": func(p *Failover) { p.Team = "gone" },
		"role not in the team": func(p *Failover) {
			p.Roles = []string{"gone"}
		},
	} {
		s, p := movableStore(t)
		allowed(t, s, p, "one", "two")
		fn(&p)
		if err := s.FailoverMoveRefusal(p, "one", "two"); err == nil {
			t.Errorf("%s: a move is allowed, want it refused", name)
		}
	}
}

func TestAMoveIsRefusedForAnUndeclaredOrCodexAccountOnEitherSide(t *testing.T) {
	t.Parallel()
	s, p := movableStore(t)
	p.Accounts = []string{"one", "two", "ghost"}
	if err := s.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
	refused(t, s, p, "one", "ghost", "ghost is not declared")
	refused(t, s, p, "ghost", "two", "ghost is not declared")
	if err := s.PutAccount(&Account{Name: "one", Harness: "codex", Metered: true}); err != nil {
		t.Fatal(err)
	}
	refused(t, s, p, "one", "two", "codex")
}

// Every role in scope is checked, not only the first; a role outside the scope
// is not.
func TestAMoveChecksEveryRoleInScopeAndNoOther(t *testing.T) {
	t.Parallel()
	for want, fn := range map[string]func(*Role){
		"codex":           func(r *Role) { r.Runtime.Name = "codex" },
		"held":            func(r *Role) { r.Held = "stored role is refused" },
		"handoff":         func(r *Role) { r.Shift = nil },
		"changes nothing": func(r *Role) { r.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/two"} },
	} {
		s, p := applied(t, twoRoles+movePolicy)
		allowed(t, s, p, "one", "two")
		editTeam(t, s, func(tm *Team) { fn(&tm.Roles[1]) })
		refused(t, s, p, "one", "two", want)
		p.Roles = []string{"builder"}
		allowed(t, s, p, "one", "two")
	}
}

func TestAMoveIsRefusedWhileTheTeamDrains(t *testing.T) {
	t.Parallel()
	s, p := movableStore(t)
	editTeam(t, s, func(tm *Team) { tm.Shift.Phase = ShiftDraining })
	refused(t, s, p, "one", "two", "shift")
}

// A shift policy with no handoff path is no handoff, and allow_no_handoff is
// kept with the policy and read by the refusal.
func TestAMoveReadsTheHandoffPathAndAllowNoHandoff(t *testing.T) {
	t.Parallel()
	s, p := movableStore(t)
	editTeam(t, s, func(tm *Team) { tm.Roles[0].Shift = &ShiftPolicy{HandoffWindow: time.Minute} })
	refused(t, s, p, "one", "two", "handoff")

	bare := strings.Replace(movable, `    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}`+"\n", "", 1)
	m, err := ParseManifestBytes([]byte(bare + movePolicy + "  allow_no_handoff: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	s = NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatal(err)
	}
	allowed(t, s, s.ListFailovers()[0], "one", "two")
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	s = NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.CloseBolt() }()
	allowed(t, s, s.ListFailovers()[0], "one", "two")
}

func TestAnEnabledReloginPolicyNeedsAHandoffOnTheSecondRoleToo(t *testing.T) {
	t.Parallel()
	bare := movable + "  - name: helper\n    replicas: 0\n    runtime: {image: claude, command: sleep}\n"
	_, err := ParseManifestBytes([]byte(bare + movePolicy))
	if err == nil || !strings.Contains(err.Error(), "handoff") || !strings.Contains(err.Error(), "helper") {
		t.Errorf("err = %v, want a refusal naming the role helper and handoff", err)
	}
	noPath := bare + "    shift: {on: max-age, max_age: 24h}\n"
	if _, err := ParseManifestBytes([]byte(noPath)); err != nil {
		t.Fatalf("control: a shift with no handoff path parses on its own: %v", err)
	}
	if _, err := ParseManifestBytes([]byte(noPath + movePolicy)); err == nil || !strings.Contains(err.Error(), "handoff") || !strings.Contains(err.Error(), "helper") {
		t.Errorf("a shift with no handoff path: err = %v, want a refusal naming the role helper and handoff", err)
	}
	narrowed := strings.Replace(movePolicy, "{team: alpha}", "{team: alpha, roles: [builder]}", 1)
	if _, err := ParseManifestBytes([]byte(bare + narrowed)); err != nil {
		t.Errorf("the role with no handoff is outside the scope: %v", err)
	}
}

// What a move changes is the login the role is on now: its env under the
// policy's override, with one spelling per directory.
func TestAMoveComparesTheLoginTheRoleIsOnNow(t *testing.T) {
	t.Parallel()
	override := func(s *Store) {
		if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: "p", Team: "alpha", Roles: []string{"builder"}, From: "one", To: "two"}); err != nil {
			t.Fatal(err)
		}
	}
	s, p := movableStore(t)
	override(s)
	refused(t, s, p, "one", "two", "changes nothing")

	s, p = movableStore(t)
	editTeam(t, s, func(tm *Team) { tm.Roles[0].Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/one"} })
	override(s)
	allowed(t, s, p, "two", "one")

	s, p = movableStore(t)
	editTeam(t, s, func(tm *Team) { tm.Roles[0].Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/two/"} })
	refused(t, s, p, "one", "two", "changes nothing")

	s, p = movableStore(t)
	if err := s.PutAccount(&Account{Name: "two", Harness: "claude", Metered: true, Env: map[string]string{"OTHER": "x"}}); err != nil {
		t.Fatal(err)
	}
	refused(t, s, p, "one", "two", "changes nothing")
}

// A hold on the account the scope leaves does not stop the move (design 2.1).
func TestAHoldOnTheSourceDoesNotStopAMove(t *testing.T) {
	t.Parallel()
	s, p := movableStore(t)
	if _, err := s.HoldFailover(FailoverHold{Kind: FailoverHoldAccount, Name: "one"}); err != nil {
		t.Fatal(err)
	}
	allowed(t, s, p, "one", "two")
	if _, err := s.HoldFailover(FailoverHold{Kind: FailoverHoldAccount, Name: "two"}); err != nil {
		t.Fatal(err)
	}
	refused(t, s, p, "one", "two", "held")
}

func TestAMoveRecordsStateBelongsToItsPolicyAndCanChange(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	rec := func(policy, state string) *FailoverMove {
		return &FailoverMove{Workspace: "demo", Policy: policy, From: "one", To: "two", State: state, StartedAt: now, ResetAt: now.Add(time.Hour)}
	}
	s, p := movableStore(t)
	for _, state := range []string{FailoverMoveRunning, FailoverMoveDone} {
		if err := s.PutFailoverMove(rec("p", state)); err != nil {
			t.Fatalf("store the move as %s: %v", state, err)
		}
	}
	if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State != FailoverMoveDone {
		t.Errorf("records = %+v, want the one move, done", got)
	}
	allowed(t, s, p, "one", "two")
	elsewhere := func(s *Store) {
		if err := s.PutFailover(&Failover{Workspace: "demo", Name: "p2", Team: "elsewhere", Accounts: []string{"one", "two"}}); err != nil {
			t.Fatal(err)
		}
	}
	elsewhere(s)
	if err := s.PutFailoverMove(rec("p2", FailoverMoveRunning)); err != nil {
		t.Fatal(err)
	}
	if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: FailoverMoveRunning, StartedAt: now.Add(time.Second), ResetAt: now.Add(time.Hour)}); err != nil {
		t.Errorf("another policy's running move stops this one: %v", err)
	}

	s, p = movableStore(t)
	elsewhere(s)
	if err := s.PutFailoverMove(rec("p2", FailoverMoveFault)); err != nil {
		t.Fatal(err)
	}
	allowed(t, s, p, "one", "two")

	// A state this build does not know is not a finished move.
	s, p = movableStore(t)
	unknown := rec("p", "asking")
	unknown.Team = "alpha"
	s.failoverMoves[unknown.Key()] = unknown
	if s.FailoverMoveRefusal(p, "one", "two") == nil {
		t.Error("a move in a state this build does not know leaves the policy movable, want a refusal")
	}
}

// The budget is moves away from the primary whose recorded reset is still
// ahead, whenever they started.
func TestMovesInWindowFollowTheRecordedReset(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	for _, tc := range []struct {
		name           string
		from, to       string
		started, reset time.Duration
		want           int
	}{
		{"old move, reset a minute ahead", "one", "two", -160 * time.Hour, time.Minute, 1},
		{"recent move, reset a minute past", "one", "two", -2 * time.Hour, -time.Minute, 0},
		{"failback", "two", "one", -2 * time.Hour, time.Hour, 0},
	} {
		s, p := movableStore(t)
		if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: tc.from, To: tc.to, State: FailoverMoveDone, StartedAt: now.Add(tc.started), ResetAt: now.Add(tc.reset)}); err != nil {
			t.Fatal(err)
		}
		if got := s.FailoverStateFor(p).MovesInWindow; got != tc.want {
			t.Errorf("%s: moves in window = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// todaysStore is a store file in the shape of the version before the move
// record: schema version 2, no move bucket, with the movable policy in it.
func todaysStore(t *testing.T) string {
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
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	editStore(t, path, func(tx *bolt.Tx) error {
		if tx.Bucket([]byte("failover_moves")) != nil {
			if err := tx.DeleteBucket([]byte("failover_moves")); err != nil {
				return err
			}
		}
		return tx.Bucket(bucketMeta).Put(metaKeySchemaVersion, encodeUint64(2))
	})
	return path
}

func editStore(t *testing.T, path string, fn func(*bolt.Tx) error) {
	t.Helper()
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(fn); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAStoreFromBeforeTheMoveRecordOpensAndAFaultIsKept(t *testing.T) {
	t.Parallel()
	path := todaysStore(t)
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatalf("open a version 2 store with no move bucket: %v", err)
	}
	p := s.ListFailovers()[0]
	allowed(t, s, p, "one", "two")
	if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: FailoverMoveFault, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	s = NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.CloseBolt() }()
	refused(t, s, s.ListFailovers()[0], "one", "two", "fault")
}

// A move record that cannot be read stops the open, or else the move.
func TestAnUnreadableMoveRecordNeverAllowsAMove(t *testing.T) {
	t.Parallel()
	path := todaysStore(t)
	editStore(t, path, func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("failover_moves"))
		if err != nil {
			return err
		}
		return b.Put([]byte("demo/p"), []byte(`{"workspace":"demo","policy":"p","state":"fa`))
	})
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		return
	}
	defer func() { _ = s.CloseBolt() }()
	if s.FailoverMoveRefusal(s.ListFailovers()[0], "one", "two") == nil {
		t.Error("the store opened over a move record it could not read and allows a move")
	}
}
