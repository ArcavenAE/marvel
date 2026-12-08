package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// failover hold, release and clear (I-1104 FO5, design sections 2.1 and 5.1).
// They change the store and the event ring and nothing else: no seat, login or
// team is touched.

func failoverDaemon(t *testing.T) *Daemon {
	t.Helper()
	store := api.NewStore()
	for _, a := range []api.Account{
		{Name: "ultra-a", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/a"}},
		{Name: "ultra-b", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/b"}},
	} {
		a := a
		if err := store.PutAccount(&a); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutFailover(&api.Failover{
		Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: api.FailoverModeDryRun,
		Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin,
	}); err != nil {
		t.Fatal(err)
	}
	return &Daemon{store: store, events: events.NewRing(0)}
}

func failoverCall(t *testing.T, h func(json.RawMessage) daemonrpc.Response, p daemonrpc.FailoverParams) string {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return h(raw).Error
}

func failoverEvents(d *Daemon, kind events.Kind) []events.Event {
	var out []events.Event
	for _, ev := range d.events.Snapshot(events.Filter{}, 0) {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func TestHoldAPolicyStoresWhoAndWhenAndEmitsOnce(t *testing.T) {
	d := failoverDaemon(t)
	p := daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra", By: "mike"}
	if e := failoverCall(t, d.handleFailoverHold, p); e != "" {
		t.Fatalf("hold: %s", e)
	}
	holds := d.store.ListFailoverHolds()
	if len(holds) != 1 || holds[0].Kind != api.FailoverHoldPolicy || holds[0].Name != "alpha-off-ultra" || holds[0].Workspace != "demo" || holds[0].By != "mike" {
		t.Fatalf("holds = %+v", holds)
	}
	if holds[0].At.IsZero() || time.Since(holds[0].At) > time.Minute {
		t.Errorf("hold time = %v, want now", holds[0].At)
	}
	evs := failoverEvents(d, events.KindFailoverHeld)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "demo/alpha-off-ultra") || !strings.Contains(evs[0].Message, "mike") {
		t.Fatalf("failover.held events = %+v, want one naming the policy and who", evs)
	}
	// A second hold on a held policy is harmless and says nothing new.
	_ = failoverCall(t, d.handleFailoverHold, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra", By: "sam"})
	if got := d.store.ListFailoverHolds(); len(got) != 1 || got[0].By != "mike" {
		t.Errorf("holds after a second hold = %+v, want the first kept", got)
	}
	if n := len(failoverEvents(d, events.KindFailoverHeld)); n != 1 {
		t.Errorf("failover.held events after a second hold = %d, want 1", n)
	}
}

func TestHoldRefusesAPolicyOrAccountItDoesNotKnow(t *testing.T) {
	d := failoverDaemon(t)
	for _, p := range []daemonrpc.FailoverParams{
		{Policy: "demo/nope", By: "mike"},
		{Account: "nope", By: "mike"},
		{By: "mike"},
		{Policy: "demo/alpha-off-ultra", Account: "ultra-b", By: "mike"},
		{Policy: "alpha-off-ultra", By: "mike"},
	} {
		if e := failoverCall(t, d.handleFailoverHold, p); e == "" {
			t.Errorf("hold %+v: no error", p)
		}
	}
	if got := d.store.ListFailoverHolds(); len(got) != 0 {
		t.Errorf("holds = %+v, want none", got)
	}
	if got := failoverEvents(d, events.KindFailoverHeld); len(got) != 0 {
		t.Errorf("failover.held events = %+v, want none", got)
	}
}

func TestReleaseAPolicyClearsTheHoldAndEmits(t *testing.T) {
	d := failoverDaemon(t)
	p := daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra", By: "mike"}
	if e := failoverCall(t, d.handleFailoverHold, p); e != "" {
		t.Fatal(e)
	}
	if e := failoverCall(t, d.handleFailoverRelease, p); e != "" {
		t.Fatalf("release: %s", e)
	}
	if got := d.store.ListFailoverHolds(); len(got) != 0 {
		t.Errorf("holds after release = %+v", got)
	}
	if got := failoverEvents(d, events.KindFailoverReleased); len(got) != 1 || !strings.Contains(got[0].Message, "demo/alpha-off-ultra") {
		t.Errorf("failover.released events = %+v, want one naming the policy", got)
	}
	// Releasing what is not held is an error, so a typo is not read as done.
	if e := failoverCall(t, d.handleFailoverRelease, p); e == "" || !strings.Contains(e, "not held") {
		t.Errorf("second release error = %q, want one saying it is not held", e)
	}
}

func TestHoldAndReleaseAnAccount(t *testing.T) {
	d := failoverDaemon(t)
	p := daemonrpc.FailoverParams{Account: "ultra-b", By: "mike"}
	if e := failoverCall(t, d.handleFailoverHold, p); e != "" {
		t.Fatalf("hold: %s", e)
	}
	holds := d.store.ListFailoverHolds()
	if len(holds) != 1 || holds[0].Kind != api.FailoverHoldAccount || holds[0].Name != "ultra-b" {
		t.Fatalf("holds = %+v", holds)
	}
	if got := failoverEvents(d, events.KindFailoverHeld); len(got) != 1 || !strings.Contains(got[0].Message, "ultra-b") {
		t.Errorf("failover.held events = %+v, want one naming the account", got)
	}
	if e := failoverCall(t, d.handleFailoverRelease, p); e != "" {
		t.Fatalf("release: %s", e)
	}
	if got := d.store.ListFailoverHolds(); len(got) != 0 {
		t.Errorf("holds after release = %+v", got)
	}
}

func TestClearRemovesTheOverrideAndTouchesNothingElse(t *testing.T) {
	d := failoverDaemon(t)
	if err := d.store.PutFailoverOverride(&api.FailoverOverride{
		Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", From: "ultra-a", To: "ultra-b", SetAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.HoldFailover(api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: "alpha-off-ultra", By: "mike", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	p := daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra", By: "mike"}
	if e := failoverCall(t, d.handleFailoverClear, p); e != "" {
		t.Fatalf("clear: %s", e)
	}
	if got := d.store.ListFailoverOverrides(); len(got) != 0 {
		t.Errorf("overrides after clear = %+v", got)
	}
	if got := d.store.ListFailoverHolds(); len(got) != 1 {
		t.Errorf("holds after clear = %+v, want the hold kept: clear is not release", got)
	}
	if got := d.store.ListFailovers(); len(got) != 1 || !got[0].Enabled {
		t.Errorf("policies after clear = %+v, want the policy untouched", got)
	}
	if e := failoverCall(t, d.handleFailoverClear, p); e == "" || !strings.Contains(e, "no override") {
		t.Errorf("second clear error = %q, want one saying there is no override", e)
	}
}

func TestTheFailoverMethodsAreLocalOnly(t *testing.T) {
	for _, m := range []string{daemonrpc.MethodFailoverHold, daemonrpc.MethodFailoverRelease, daemonrpc.MethodFailoverClear} {
		if _, ok := methodTable[m]; !ok {
			t.Errorf("%s is not in the method table", m)
			continue
		}
		if !localOnlyMethods[m] {
			t.Errorf("%s is not local only: hold and release follow team.hibernate", m)
		}
	}
}

func TestGetFailoversCarriesTheHold(t *testing.T) {
	d := failoverDaemon(t)
	if e := failoverCall(t, d.handleFailoverHold, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra", By: "mike"}); e != "" {
		t.Fatal(e)
	}
	resp := d.handleGet(mustMarshal(t, map[string]any{"resource_type": "failovers"}))
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	var rows []api.FailoverView
	if err := json.Unmarshal(resp.Result, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "alpha-off-ultra" || rows[0].Hold == nil || rows[0].Hold.By != "mike" {
		t.Errorf("get failovers = %+v, want the policy with mike's hold", rows)
	}
}

// A hold from a client that names no one is still recorded, as "unknown", so
// the HOLD column and the event always say who.
func TestHoldWithNoByIsRecordedAsUnknown(t *testing.T) {
	d := failoverDaemon(t)
	if e := failoverCall(t, d.handleFailoverHold, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"}); e != "" {
		t.Fatalf("hold: %s", e)
	}
	holds := d.store.ListFailoverHolds()
	if len(holds) != 1 || holds[0].By != "unknown" {
		t.Fatalf("holds = %+v, want one held by unknown", holds)
	}
	evs := failoverEvents(d, events.KindFailoverHeld)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "held by unknown") {
		t.Fatalf("failover.held events = %+v, want one saying held by unknown", evs)
	}
}
