package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A clear is kept on the move record: a fault off the primary that named
// every role, with none moved, stops naming them, also after a restart.
func TestAClearedFaultOffThePrimaryStaysCleared(t *testing.T) {
	x, _, path := newLiveFixture(t)
	x.r.teams = x.f
	onSecondAccount(t, x, map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"})
	x.f.missing = true
	for range 3 {
		x.now = x.now.Add(5 * time.Second)
		x.f.now = x.now
		p := x.offer()
		p.From, p.To = "ultra-b", "ultra-c"
		x.r.tick([]failoverProposal{p}, x.now)
	}
	if v := moveView(t, x); v.Move.State != api.FailoverMoveFault || v.MoveCleared {
		t.Fatalf("setup: %+v cleared %v, want a fault not cleared", v.Move, v.MoveCleared)
	}
	if _, _, err := x.d.store.ClearFailover("demo", x.p.Name); err != nil {
		t.Fatal(err)
	}
	if err := x.d.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	again := api.NewStore()
	if err := again.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.CloseBolt() }()
	views := again.ListFailoverViews()
	if len(views) != 1 || views[0].Move == nil || views[0].Move.ClearedAt.IsZero() || !views[0].MoveCleared {
		t.Errorf("views after a restart = %+v, want the move cleared and dated", views)
	}
}

// refusedUnsaved refuses the shift and fails every write from then on.
type refusedUnsaved struct{ *liveStep }

func (r *refusedUnsaved) ShiftAskedRole(_, _ string) error {
	r.store.FailWritesForTest(func() error { return errors.New("disk full") })
	return errors.New("not admitted")
}

// A refused shift never began, also when the fault could not be saved at once.
func TestARefusedShiftThatWasNotSavedNamesNoRole(t *testing.T) {
	x, l, _ := newLiveFixture(t)
	x.r.teams = &refusedUnsaved{liveStep: l}
	x.run(2)
	x.d.store.FailWritesForTest(nil)
	x.r.teams = l
	x.run(3)

	m := theMove(t, x)
	if m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "not admitted") {
		t.Fatalf("move = %s %q, want a fault with the refusal", m.State, m.Detail)
	}
	if strings.Contains(m.Detail, "--role builder") || strings.Contains(m.Detail, "not confirmed") {
		t.Errorf("detail = %q, want builder neither shifted nor to be shifted back", m.Detail)
	}
}
