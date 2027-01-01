package daemon

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The clear a person runs goes through the store's one step: beside a start
// from the account it clears, one of the two is refused. The other policies'
// records make a clear that reads a list first, and acts on it after, slow
// enough for the start to come between.
func TestTheClearVerbAndAStartNeverBothSucceed(t *testing.T) {
	d := failoverDaemon(t)
	if err := d.store.PutAccount(&api.Account{Name: "ultra-c", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateTeam(&api.Team{Workspace: "demo", Name: "alpha", Roles: []api.Role{{
		Name: "builder", Runtime: api.Runtime{Name: "claude", Command: "sleep"}, Shift: &api.ShiftPolicy{Handoff: "/h/{session}.md"},
	}}}); err != nil {
		t.Fatal(err)
	}
	p := d.store.ListFailovers()[0]
	p.Mode, p.Accounts = api.FailoverModeEnabled, []string{"ultra-a", "ultra-b", "ultra-c"}
	if err := d.store.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
	params := mustParams(t, daemonrpc.FailoverParams{Policy: p.Key()})
	now := time.Now().UTC()
	for i := range 2000 {
		if err := d.store.PutFailoverMove(&api.FailoverMove{
			Workspace: "other", Policy: "q", Team: "beta", Direction: api.FailoverDirectionFailover, From: "ultra-a", To: "ultra-b",
			State: api.FailoverMoveDone, StartedAt: now.Add(time.Duration(i) * time.Second), ResetAt: now.Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	both, neither := 0, 0
	const pairs = 100
	for i := range pairs {
		if err := d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: p.Name, Team: "alpha", From: "ultra-a", To: "ultra-b"}); err != nil {
			t.Fatal(err)
		}
		m := api.FailoverMove{
			Workspace: "demo", Policy: p.Name, From: "ultra-b", To: "ultra-c", State: api.FailoverMoveRunning,
			StartedAt: now.Add(time.Duration(i) * time.Second), ResetAt: now.Add(time.Hour),
		}
		var begun error
		var cleared daemonrpc.Response
		var wg sync.WaitGroup
		gate := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-gate
			time.Sleep(time.Duration(i) * 20 * time.Microsecond)
			begun = d.store.BeginFailoverMove(p, &m)
		}()
		go func() { defer wg.Done(); <-gate; cleared = d.handleFailoverClear(params) }()
		close(gate)
		wg.Wait()
		switch {
		case begun == nil && cleared.Error == "":
			both++
		case begun != nil && cleared.Error != "":
			neither++
		}
		if begun == nil {
			m.State = api.FailoverMoveStopped
			if err := d.store.PutFailoverMove(&m); err != nil {
				t.Fatal(err)
			}
		}
	}
	if both != 0 || neither != 0 {
		t.Errorf("of %d pairs, both succeeded %d times and neither %d times, want 0 and 0", pairs, both, neither)
	}
}

// A refused clear says what a person does next.
func TestARefusedClearNamesWhatToDo(t *testing.T) {
	for state, want := range map[string]string{
		api.FailoverMoveRunning: "run it again",
	} {
		d := failoverDaemon(t)
		p := d.store.ListFailovers()[0]
		if err := d.store.PutFailoverMove(&api.FailoverMove{
			Workspace: p.Workspace, Policy: p.Name, Team: p.Team, Direction: api.FailoverDirectionFailover, From: "ultra-a", To: "ultra-b",
			State: state, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		if got := d.handleFailoverClear(mustParams(t, daemonrpc.FailoverParams{Policy: p.Key()})).Error; !strings.Contains(got, want) {
			t.Errorf("%s: clear says %q, want it to say %q", state, got, want)
		}
	}
}
