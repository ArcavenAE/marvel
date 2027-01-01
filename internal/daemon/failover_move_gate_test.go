package daemon

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// clear ends the fault and keeps its record, so the cooldown still counts from
// that move, and the end is stored.
func TestClearKeepsTheFaultsRecordAndStoresItsEnd(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	d := &Daemon{store: api.NewStore(), events: failoverDaemon(t).events}
	if err := d.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutFailover(&api.Failover{
		Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: api.FailoverModeDryRun,
		Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin,
	}); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC()
	if err := d.store.PutFailoverMove(&api.FailoverMove{
		Workspace: "demo", Policy: "alpha-off-ultra", From: "ultra-a", To: "ultra-b",
		State: api.FailoverMoveFault, StartedAt: started, ResetAt: started.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if resp := d.handleFailoverClear(mustParams(t, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"})); resp.Error != "" {
		t.Fatalf("clear: %s", resp.Error)
	}
	check := func(when string, s *api.Store) {
		st := s.FailoverStateFor(s.ListFailovers()[0])
		if st.Fault != "" || !st.LastMoveAt.Equal(started) {
			t.Errorf("%s: state = %+v, want no fault and the last move at %v", when, st, started)
		}
		if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State == api.FailoverMoveFault {
			t.Errorf("%s: records = %+v, want the one move, no longer a fault", when, got)
		}
	}
	check("after clear", d.store)
	if err := d.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	s := api.NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.CloseBolt() }()
	check("after a restart", s)
}

// clear is for a fault or an override. It does not end a move that runs.
func TestClearDoesNotEndARunningMove(t *testing.T) {
	t.Parallel()
	d := failoverDaemon(t)
	if err := d.store.PutFailoverMove(&api.FailoverMove{
		Workspace: "demo", Policy: "alpha-off-ultra", From: "ultra-a", To: "ultra-b",
		State: api.FailoverMoveRunning, StartedAt: time.Now().UTC(), ResetAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", From: "ultra-a", To: "ultra-b"}); err != nil {
		t.Fatal(err)
	}
	resp := d.handleFailoverClear(mustParams(t, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"}))
	if !strings.Contains(resp.Error, "running") {
		t.Errorf("clear: error = %q, want a refusal naming the running move", resp.Error)
	}
	if got := d.store.ListFailoverOverrides(); len(got) != 1 || got[0].To != "ultra-b" {
		t.Errorf("overrides = %+v, want the override unchanged", got)
	}
	if got := d.store.ListFailoverMoves(); len(got) != 1 || got[0].State != api.FailoverMoveRunning {
		t.Errorf("records = %+v, want the running move unchanged", got)
	}
	if st := d.store.FailoverStateFor(d.store.ListFailovers()[0]); !st.Busy {
		t.Errorf("state after clear = %+v, want the running move still busy", st)
	}
}
