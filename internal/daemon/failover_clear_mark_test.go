package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// failAfter lets n writes through and fails the rest.
func failAfter(x *runFixture, n int) {
	x.d.store.FailWritesForTest(func() error {
		if n > 0 {
			n--
			return nil
		}
		return errors.New("disk full")
	})
}

func reopen(t *testing.T, x *runFixture, path string) {
	t.Helper()
	x.d.store.FailWritesForTest(nil)
	if err := x.d.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	again := api.NewStore()
	if err := again.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.CloseBolt() })
	x.d.store = again
}

// A clear whose mark was not written says so and what it did, and a second
// clear writes the mark.
func TestAClearThatWasNotRecordedIsRecordedByTheNextOne(t *testing.T) {
	for name, tc := range map[string]struct {
		missing bool
		writes  int
		did     []string
	}{
		"an override and a fault": {missing: true, writes: 2, did: []string{"override cleared", "fault ended"}},
		"an override alone":       {writes: 1, did: []string{"override cleared"}},
	} {
		t.Run(name, func(t *testing.T) {
			x, _, path := newLiveFixture(t)
			x.r.teams = x.f
			onSecondAccount(t, x, map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"})
			x.f.missing = tc.missing
			for range 12 {
				x.now = x.now.Add(5 * time.Second)
				x.f.now = x.now
				var props []failoverProposal
				if len(x.d.store.ListFailoverMoves()) == 0 {
					p := x.offer()
					p.From, p.To = "ultra-b", "ultra-c"
					props = []failoverProposal{p}
				}
				x.r.tick(props, x.now)
			}
			if got := x.state(); got == api.FailoverMoveRunning {
				t.Fatalf("setup: move = %s, want it ended", got)
			}
			call := daemonrpc.FailoverParams{Policy: "demo/" + x.p.Name}
			failAfter(x, tc.writes)
			got := failoverCall(t, x.d.handleFailoverClear, call)
			for _, w := range append(tc.did, "not recorded", "run clear again") {
				if !strings.Contains(got, w) {
					t.Errorf("first clear lacks %q: %q", w, got)
				}
			}
			reopen(t, x, path)
			if got := failoverCall(t, x.d.handleFailoverClear, call); got != "" {
				t.Errorf("second clear: %s", got)
			}
			v := moveView(t, x)
			if !v.MoveCleared || v.Move.ClearedAt.IsZero() {
				t.Errorf("after the second clear: cleared %v, move %+v", v.MoveCleared, v.Move)
			}
			if got := failoverCall(t, x.d.handleFailoverClear, call); !strings.Contains(got, "no override or fault") {
				t.Errorf("third clear: %q, want nothing left", got)
			}
		})
	}
}
