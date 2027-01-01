package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// The daemon's wiring of the executor: the host switch, the tick after each
// evaluation, the record files, and what a person is told about a stopped move.

const switchSock = "/tmp/marvel-switch-test.sock"

// switchHome points HOME at a scratch home holding config, or none for "".
func switchHome(t *testing.T, config string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MARVEL_HOME", "")
	if config == "" {
		return
	}
	if err := os.MkdirAll(filepath.Join(home, ".marvel"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".marvel", "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func switchConfig(value string) string {
	return "clusters:\n  - name: mine\n    socket: " + switchSock + "\n" + value
}

func switchTeam(t *testing.T, store *api.Store) {
	t.Helper()
	var roles []api.Role
	for _, name := range []string{"supervisor", "builder"} {
		roles = append(roles, api.Role{Name: name, Runtime: api.Runtime{Name: "claude", Command: "sleep"}, Shift: &api.ShiftPolicy{Handoff: "/h/{session}.md"}})
	}
	if err := store.CreateTeam(&api.Team{Workspace: "demo", Name: "alpha", Roles: roles}); err != nil {
		t.Fatal(err)
	}
}

// proposing is a daemon whose next evaluation proposes a failover of an
// enabled policy, with the config loaded.
func proposing(t *testing.T, config string) (*Daemon, string) {
	t.Helper()
	switchHome(t, config)
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	switchTeam(t, d.store)
	d.teamCtrl = team.NewController(d.store, nil)
	// A move starts only over roles with a live seat.
	f := &fakeStep{t: t, store: d.store, now: foT0.Add(-time.Hour)}
	for _, role := range []string{"supervisor", "builder"} {
		f.seat(role, role+"-g1-0", "/logins/a")
	}
	foPolicy(t, d, func(p *api.Failover) {
		p.Mode, p.Roles = api.FailoverModeEnabled, []string{"supervisor", "builder"}
	})
	d.loadFailoverMoves(switchSock)
	return d, dir
}

func TestTheHostSwitchLetsAProposalStartAMove(t *testing.T) {
	d, dir := proposing(t, switchConfig("    failover_moves: true\n"))
	over(t, d, foT0)
	if got := d.store.ListFailoverMoves(); len(got) != 1 {
		t.Fatalf("switch on, a standing proposal: %d move records, want one", len(got))
	}
	before := recordFile(t, filepath.Join(dir, "demo", "alpha-off-ultra"), "before")
	for _, want := range []string{"ultra-a", "ultra-b", "seven_day", "95", "demo/seat", "2026-12-04T12:00:00Z", "2026-12-07T12:00:00Z", "supervisor", "builder"} {
		if !strings.Contains(before, want) {
			t.Errorf("the before record lacks %q: %s", want, before)
		}
	}
}

// A daemon whose switch is off, or whose config cannot be read, starts no move
// and still ends the one a stopped daemon left, with or without a policy.
func TestAnyHostEndsAMoveAStoppedDaemonLeft(t *testing.T) {
	for _, tc := range []struct{ name, config string }{
		{"no config", ""},
		{"switch off", switchConfig("    failover_moves: false\n")},
		{"unreadable config", "clusters: ["},
		{"switch on", switchConfig("    failover_moves: true\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			switchHome(t, tc.config)
			store := api.NewStore()
			switchTeam(t, store)
			if err := store.PutFailoverMove(&api.FailoverMove{
				Workspace: "demo", Policy: "gone", Team: "alpha", Roles: []string{"builder"}, Direction: api.FailoverDirectionFailover,
				From: "ultra-a", To: "ultra-b", State: api.FailoverMoveRunning, StartedAt: foT0, ResetAt: foT0.Add(48 * time.Hour), Step: "builder",
			}); err != nil {
				t.Fatal(err)
			}
			d := &Daemon{store: store, events: events.NewRing(16), accounts: api.NewAccountReadings(), failoverEval: newFailoverEvaluator(t.TempDir()), teamCtrl: team.NewController(store, nil)}
			d.loadFailoverMoves(switchSock)
			d.evaluateFailovers(foT0)
			if got := store.ListFailoverMoves()[0].State; got != api.FailoverMoveFault {
				t.Errorf("state = %s after an evaluation, want fault", got)
			}
		})
	}
}

func TestAHostWithTheSwitchOffStartsNoMoveButProposes(t *testing.T) {
	d, _ := proposing(t, switchConfig(""))
	over(t, d, foT0)
	if len(d.failoverProposals()) != 1 {
		t.Fatal("the proposal does not stand")
	}
	if got := d.store.ListFailoverMoves(); len(got) != 0 {
		t.Errorf("%d move records with the switch unset, want none", len(got))
	}
	// The same proposal on a host with the switch on does start one.
	on, _ := proposing(t, switchConfig("    failover_moves: true\n"))
	over(t, on, foT0)
	if got := on.store.ListFailoverMoves(); len(got) != 1 {
		t.Errorf("control: %d move records with the switch on, want one", len(got))
	}
}

// recordFile is the one record of the kind under dir.
func recordFile(t *testing.T, dir, kind string) string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "*-"+kind+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 {
		t.Fatalf("%d %s records under %s, want one", len(found), kind, dir)
	}
	data, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAFinishedMoveLeavesABeforeAndAnAfterRecord(t *testing.T) {
	x := newRunFixture(t)
	x.r.dir = t.TempDir()
	x.run(12)
	if x.state() != api.FailoverMoveDone {
		t.Fatalf("state = %s, want done", x.state())
	}
	dir := filepath.Join(x.r.dir, "demo", x.p.Name)
	before, after := recordFile(t, dir, "before"), recordFile(t, dir, "after")
	if !strings.Contains(before, "builder-g1-0") || strings.Contains(before, "builder-g2-0") {
		t.Errorf("before record does not name the seats as they were: %s", before)
	}
	for _, want := range []string{"builder-g2-0", "supervisor-g2-0", "ultra-b"} {
		if !strings.Contains(after, want) {
			t.Errorf("after record lacks %q: %s", want, after)
		}
	}
}

const stoppedPlacement = "on ultra-b: builder; on ultra-a: supervisor"

// A person's stop, by hold or by disabling the policy, ends the move after the
// role in hand. The listing and the event say which role is on which account.
func TestAStoppedMoveSaysWhereEachRoleIs(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		stop      func(*runFixture)
	}{
		{"policy held", "the policy is held", func(x *runFixture) {
			x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
		}},
		{"target held", "account ultra-b is held", func(x *runFixture) {
			x.hold(t, api.FailoverHold{Kind: api.FailoverHoldAccount, Name: "ultra-b"})
		}},
		{"policy disabled", "the policy is no longer enabled", func(x *runFixture) {
			p := x.d.store.ListFailovers()[0]
			p.Enabled = false
			if err := x.d.store.PutFailover(&p); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newRunFixture(t)
			x.r.dir = t.TempDir()
			x.run(2)
			tc.stop(x)
			x.run(8)
			listing, err := json.Marshal(x.d.failoverViews())
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{tc.why, stoppedPlacement} {
				if !strings.Contains(string(listing), want) {
					t.Errorf("the listing lacks %q: %s", want, listing)
				}
			}
			got := failoverEvents(x.d, events.KindFailoverStopped)
			if len(got) != 1 {
				t.Fatalf("%d stopped events, want one", len(got))
			}
			for _, want := range []string{tc.why, stoppedPlacement, "-before.json"} {
				if !strings.Contains(got[0].Message, want) {
					t.Errorf("the stopped event lacks %q: %s", want, got[0].Message)
				}
			}
		})
	}
}

// After a stopped move some roles are on the target, so a move of the whole
// scope is refused. The refusal says what a person can do.
func TestTheRefusalAfterAStoppedMoveSaysWhatToDo(t *testing.T) {
	x := newRunFixture(t)
	x.run(2)
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(8)
	if _, err := x.d.store.ReleaseFailover(api.FailoverHoldPolicy, "demo", x.p.Name); err != nil {
		t.Fatal(err)
	}
	err := x.d.store.FailoverMoveRefusal(x.p, "ultra-a", "ultra-b")
	if err == nil {
		t.Fatal("a move of the whole scope is allowed with one role already on the target")
	}
	for _, want := range []string{"run marvel failover clear demo/alpha-off-ultra", "marvel shift demo/alpha --role builder", "first login", "propose the move again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q: %v", want, err)
		}
	}
}
