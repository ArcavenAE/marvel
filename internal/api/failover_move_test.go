package api

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The move record and the refusals of the relogin executor (design sections
// 4 and 5.1). Nothing here moves a seat.

const movable = `workspace:
  name: demo
accounts:
- name: one
  harness: claude
  env: {CLAUDE_CONFIG_DIR: /logins/one}
- name: two
  harness: claude
  env: {CLAUDE_CONFIG_DIR: /logins/two}
- name: three
  harness: claude
  env: {CLAUDE_CONFIG_DIR: /logins/three}
teams:
- name: alpha
  roles:
  - name: builder
    replicas: 0
    runtime: {image: claude, command: sleep}
    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}
`

const movePolicy = `failovers:
- name: p
  scope: {team: alpha}
  accounts: [one, two]
  action: relogin
  mode: enabled
`

func movableStore(t *testing.T) (*Store, Failover) {
	t.Helper()
	m, err := ParseManifestBytes([]byte(movable + movePolicy))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	s := NewStore()
	if err := m.Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return s, s.ListFailovers()[0]
}

func TestAnEnabledReloginPolicyNeedsAHandoffOnEveryRole(t *testing.T) {
	t.Parallel()
	bare := strings.Replace(movable, `    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}`+"\n", "", 1)
	_, err := ParseManifestBytes([]byte(bare + movePolicy))
	if err == nil || !strings.Contains(err.Error(), "handoff") || !strings.Contains(err.Error(), "builder") {
		t.Errorf("enabled relogin over a role with no handoff: err = %v, want a refusal naming the role and handoff", err)
	}
	for name, policy := range map[string]string{
		"allow_no_handoff": movePolicy + "  allow_no_handoff: true\n",
		"dry-run":          strings.Replace(movePolicy, "mode: enabled", "mode: dry-run", 1),
		"disabled":         movePolicy + "  enabled: false\n",
		"swap-team": strings.Replace(movePolicy, "action: relogin", "action: swap-team\n  mirror: beta", 1) +
			"",
	} {
		base := bare
		if name == "swap-team" {
			base += "- name: beta\n  roles:\n  - name: builder\n    replicas: 0\n    runtime: {image: claude, command: sleep}\n"
		}
		if _, err := ParseManifestBytes([]byte(base + policy)); err != nil {
			t.Errorf("%s: refused, want it applied as today: %v", name, err)
		}
	}
}

func TestAMoveIsRefused(t *testing.T) {
	t.Parallel()
	edit := func(fn func(*Team)) func(*testing.T, *Store, *Failover, *string, *string) {
		return func(t *testing.T, s *Store, _ *Failover, _, _ *string) {
			if err := s.UpdateTeam("demo/alpha", func(live *Team) error { fn(live); return nil }); err != nil {
				t.Fatal(err)
			}
		}
	}
	account := func(a Account) func(*testing.T, *Store, *Failover, *string, *string) {
		return func(t *testing.T, s *Store, _ *Failover, _, _ *string) {
			if err := s.PutAccount(&a); err != nil {
				t.Fatal(err)
			}
		}
	}
	policy := func(fn func(*Failover)) func(*testing.T, *Store, *Failover, *string, *string) {
		return func(_ *testing.T, _ *Store, p *Failover, _, _ *string) { fn(p) }
	}
	hold := func(h FailoverHold) func(*testing.T, *Store, *Failover, *string, *string) {
		return func(t *testing.T, s *Store, _ *Failover, _, _ *string) {
			if _, err := s.HoldFailover(h); err != nil {
				t.Fatal(err)
			}
		}
	}
	move := func(state string) func(*testing.T, *Store, *Failover, *string, *string) {
		return func(t *testing.T, s *Store, _ *Failover, _, _ *string) {
			if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: state, StartedAt: time.Now(), ResetAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Store, *Failover, *string, *string)
		want   string
	}{
		{"disabled", policy(func(p *Failover) { p.Enabled = false }), "disabled"},
		{"dry-run", policy(func(p *Failover) { p.Mode = FailoverModeDryRun }), "dry-run"},
		{"swap-team", policy(func(p *Failover) { p.Action = FailoverActionSwapTeam }), "relogin"},
		{"policy held", hold(FailoverHold{Kind: FailoverHoldPolicy, Workspace: "demo", Name: "p"}), "held"},
		{"target held", hold(FailoverHold{Kind: FailoverHoldAccount, Name: "two"}), "held"},
		{"move running", move(FailoverMoveRunning), "move"},
		{"move faulted", move(FailoverMoveFault), "fault"},
		{"target not listed", func(_ *testing.T, _ *Store, _ *Failover, _, to *string) { *to = "three" }, "three"},
		{"source not listed", func(_ *testing.T, _ *Store, _ *Failover, from, _ *string) { *from = "three" }, "three"},
		{"unmetered target", account(Account{Name: "two", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/two"}}), "metered"},
		{"codex account", account(Account{Name: "two", Harness: "codex", Metered: true}), "codex"},
		{"codex role", edit(func(tm *Team) { tm.Roles[0].Runtime.Name = "codex" }), "codex"},
		{"no handoff", edit(func(tm *Team) { tm.Roles[0].Shift = nil }), "handoff"},
		{"hibernated", edit(func(tm *Team) { tm.Hibernate = &HibernateMark{} }), "hibernat"},
		{"shifting", edit(func(tm *Team) { tm.Shift.Phase = ShiftLaunching }), "shift"},
		{"pruning", edit(func(tm *Team) { tm.Pruning = &TeamPruning{} }), "prun"},
		{"held role", edit(func(tm *Team) { tm.Roles[0].Held = "stored role is refused" }), "held"},
		{"env changes nothing", account(Account{Name: "two", Harness: "claude", Metered: true}), "changes nothing"},
		{"env already the role's", edit(func(tm *Team) { tm.Roles[0].Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/two"} }), "changes nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p := movableStore(t)
			from, to := "one", "two"
			if err := s.FailoverMoveRefusal(p, from, to); err != nil {
				t.Fatalf("control: a movable policy is refused: %v", err)
			}
			tc.change(t, s, &p, &from, &to)
			if err := s.FailoverMoveRefusal(p, from, to); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want a refusal saying %q", err, tc.want)
			}
		})
	}
}

func TestMoveRecordsShapeThePolicyState(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	put := func(s *Store, state string, started, reset time.Time) error {
		return s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: state, StartedAt: started, ResetAt: reset})
	}

	s, p := movableStore(t)
	if err := put(s, FailoverMoveRunning, now, now.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if st := s.FailoverStateFor(p); !st.Busy {
		t.Errorf("running move: state = %+v, want busy", st)
	}
	if err := put(s, FailoverMoveRunning, now.Add(time.Second), now.Add(48*time.Hour)); err == nil {
		t.Error("a second move was stored while one runs, want a refusal")
	}

	s, p = movableStore(t)
	if err := put(s, FailoverMoveFault, now, now.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if st := s.FailoverStateFor(p); st.Fault == "" || !st.TargetFault["two"] || st.Busy {
		t.Errorf("faulted move: state = %+v, want a fault, the target marked and not busy", st)
	}

	s, p = movableStore(t)
	for _, started := range []time.Time{now.Add(-100 * time.Hour), now} {
		reset := started.Add(48 * time.Hour)
		if err := put(s, FailoverMoveDone, started, reset); err != nil {
			t.Fatal(err)
		}
	}
	if st := s.FailoverStateFor(p); !st.LastMoveAt.Equal(now) || st.MovesInWindow != 1 || st.Fault != "" || st.Busy {
		t.Errorf("done moves: state = %+v, want the later start and one move in the window still open", st)
	}
}

func TestAMoveRecordSurvivesARestartAndAStoreWithoutTheBucketOpens(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	open := func() *Store {
		s := NewStore()
		if err := s.OpenBolt(path); err != nil {
			t.Fatalf("open: %v", err)
		}
		return s
	}
	if err := open().CloseBolt(); err != nil {
		t.Fatal(err)
	}
	// A store as today's marvel writes it: no move bucket.
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte("failover_moves")) == nil {
			return nil
		}
		return tx.DeleteBucket([]byte("failover_moves"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := open()
	if err := s.PutFailover(&Failover{Workspace: "demo", Name: "p", Team: "alpha", Accounts: []string{"one", "two"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutFailoverMove(&FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: FailoverMoveRunning, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer func() { _ = s.CloseBolt() }()
	if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State != FailoverMoveRunning || got[0].To != "two" {
		t.Errorf("moves after a restart = %+v, want the running one", got)
	}
}
