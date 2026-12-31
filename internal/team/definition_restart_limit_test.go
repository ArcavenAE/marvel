package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// At max_restarts no new seat is made, and the live old one is kept: new panes
// die at once, the reap charges each, and the windows pass.
func TestAtTheRestartLimitTheOldSeatIsNeverEnded(t *testing.T) {
	for name, limit := range map[string]int{"limit 1": 1, "limit 3": 3} {
		t.Run(name, func(t *testing.T) {
			f, seats := startedDefinition(t, 1)
			if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error { tm.Roles[0].MaxRestarts = limit; return nil }); err != nil {
				t.Fatal(err)
			}
			old := seats[0]
			f.driver.dies.Store(true)
			f.sicken(old.Key())
			at := time.Now().UTC()
			f.ctrl.now = func() time.Time { return at }
			for i := 0; i < 10; i++ {
				f.passes(5)
				if !f.has(old.Key()) {
					t.Fatalf("step %d: the old seat is gone, seats = %v, restarts = %d", i, keysOf(f.seats()), f.restarts())
				}
				at = at.Add(time.Minute)
			}
			if st, err := f.driver.PaneStatus(old.PaneID); err != nil || !st.Exists {
				t.Errorf("old pane = %+v, %v, want it kept", st, err)
			}
			if got := keysOf(f.seats()); len(got) != 1 || len(f.pairs()) != 0 || f.restarts() != limit {
				t.Errorf("seats = %v, pairs = %v, restarts = %d, want the old seat alone at %d", got, f.pairs(), f.restarts(), limit)
			}
		})
	}
}

func TestAnOldSeatThatCrashesDuringItsRestartIsCountedOnce(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	old := seats[0]
	f.sicken(old.Key())
	f.passes(8)
	if len(f.pairs()) != 1 || len(f.seats()) != 2 {
		t.Fatalf("control: pairs = %v, seats = %v", f.pairs(), keysOf(f.seats()))
	}
	if err := f.driver.Driver.KillPane(old.PaneID); err != nil {
		t.Fatal(err)
	}
	f.passes(3)
	if !f.passUntil(func() bool { f.beat(); return len(f.pairs()) == 0 }) {
		t.Fatalf("the replacement still stands: %v, seats = %v", f.pairs(), keysOf(f.seats()))
	}
	if n := f.restarts(); n != 1 {
		t.Errorf("restarts = %d, want 1", n)
	}
}

// A headless or scheduled definition seat is a run: it takes the plain restart.
func TestARunOfADefinitionRoleIsNotReplaced(t *testing.T) {
	for name, make := range map[string]func(*api.Role){
		"headless": func(r *api.Role) { r.Runtime.Mode = api.RuntimeModeHeadless },
		"scheduled": func(r *api.Role) {
			r.Schedule = &api.SchedulePolicy{Cron: "0 6 * * *", Timezone: "Etc/UTC"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, seats := startedDefinition(t, 1)
			tm, err := f.store.GetTeam(restartTeam)
			if err != nil {
				t.Fatal(err)
			}
			make(&tm.Roles[0])
			f.ctrl.mu.Lock()
			f.ctrl.restartSession(&seats[0], &tm, &tm.Roles[0])
			f.ctrl.mu.Unlock()
			if f.has(seats[0].Key()) || len(f.pairs()) != 0 {
				t.Errorf("seats = %v, pairs = %v, want the seat ended and no replacement", keysOf(f.seats()), f.pairs())
			}
		})
	}
}
