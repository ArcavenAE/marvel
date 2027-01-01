package team

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// An unused pre-flight pass loses its password file only if the reconcile loop
// asks, whatever the loop is holding back.
func TestTheReconcileLoopExpiresPreflightPasses(t *testing.T) {
	team := func(change func(*api.Team)) func(*api.Store, *Controller) {
		return func(store *api.Store, _ *Controller) {
			t.Helper()
			if err := store.CreateWorkspace(&api.Workspace{Name: "acme"}); err != nil {
				t.Fatal(err)
			}
			tm := &api.Team{Name: "squad", Workspace: "acme"}
			change(tm)
			if err := store.CreateTeam(tm); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, arrange := range map[string]func(*api.Store, *Controller){
		"no team":                   func(*api.Store, *Controller) {},
		"a held team":               team(func(tm *api.Team) { tm.ConvergencePosture = api.PostureHold }),
		"a hibernated team":         team(func(tm *api.Team) { tm.Hibernate = &api.HibernateMark{State: api.HibernateHibernated} }),
		"a pass that returns early": func(_ *api.Store, c *Controller) { c.Suspended = func() bool { return true } },
	} {
		t.Run(name, func(t *testing.T) {
			store := api.NewStore()
			mgr := session.NewManager(store, fake.New())
			ctrl := NewController(store, mgr)
			arrange(store, ctrl)
			var expired atomic.Int32
			mgr.PreflightHook = func(call string) {
				if call == "expire" {
					expired.Add(1)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); ctrl.Run(ctx, 10*time.Millisecond) }()
			deadline := time.Now().Add(3 * time.Second)
			for expired.Load() < 2 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
			<-done
			if got := expired.Load(); got < 2 {
				t.Errorf("the loop expired passes %d times, want each tick", got)
			}
		})
	}
}
