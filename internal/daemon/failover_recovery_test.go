package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The way back from a move stopped part way: clear, shift the moved role, and
// the next evaluation proposes the whole scope again, which is accepted.
func TestAfterClearAndShiftAStoppedMoveCanBeMadeAgain(t *testing.T) {
	d := evalDaemon(t, nil, t.TempDir())
	switchTeam(t, d.store)
	foPolicy(t, d, func(p *api.Failover) {
		p.Mode, p.Roles = api.FailoverModeEnabled, []string{"supervisor", "builder"}
	})
	f := &fakeStep{t: t, store: d.store, now: foT0.Add(-time.Hour)}
	for _, role := range []string{"supervisor", "builder"} {
		f.seat(role, role+"-g1-0", "/logins/a")
	}
	f.now = foT0
	r := &failoverRunner{store: d.store, teams: f, events: d.events, on: true, dir: t.TempDir()}

	over(t, d, foT0)
	r.tick(d.failoverProposals(), foT0)
	r.tick(nil, foT0.Add(5*time.Second))
	r.tick(nil, foT0.Add(10*time.Second))
	if _, err := d.store.HoldFailover(api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: "alpha-off-ultra"}); err != nil {
		t.Fatal(err)
	}
	r.tick(nil, foT0.Add(15*time.Second))
	moves := d.store.ListFailoverMoves()
	if len(moves) != 1 || moves[0].State != api.FailoverMoveStopped || len(moves[0].Moved) != 1 || moves[0].Moved[0] != "builder" {
		t.Fatalf("moves = %+v, want one stopped after builder", moves)
	}
	if _, err := d.store.ReleaseFailover(api.FailoverHoldPolicy, "demo", "alpha-off-ultra"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.store.ClearFailover("demo", "alpha-off-ultra"); err != nil {
		t.Fatal(err)
	}
	// marvel shift demo/alpha --role builder, with no override left: the new
	// seat comes up on the login its definition gives, the first one.
	for _, seat := range d.store.ListSessionsByTeamRole("demo", "alpha", "builder") {
		if err := d.store.DeleteSession(seat.Key()); err != nil {
			t.Fatal(err)
		}
	}
	f.seat("builder", "builder-g3-0", "/logins/a")

	later := foT0.Add(3 * time.Hour)
	over(t, d, later)
	got := d.failoverProposals()
	if len(got) != 1 {
		t.Fatalf("proposals = %+v (decision %q), want the move proposed again", got, foView(t, d).Decision)
	}
	f.now = later
	r.tick(got, later)
	if moves := d.store.ListFailoverMoves(); len(moves) != 2 {
		t.Errorf("moves = %+v, refusal = %v, want a second move accepted", moves, d.store.FailoverMoveRefusal(got[0].Policy, "ultra-a", "ultra-b"))
	}
}
