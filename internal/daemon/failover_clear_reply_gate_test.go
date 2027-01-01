package daemon

import (
	"strings"
	"sync"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The reply to a clear describes the override that clear removed. Read on its
// own beforehand, one stored in between is removed and not described.
func TestTheClearReplyDescribesWhatItRemoved(t *testing.T) {
	d := failoverDaemon(t)
	p := d.store.ListFailovers()[0]
	params := mustParams(t, daemonrpc.FailoverParams{Policy: p.Key()})
	const rounds = 3000
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: p.Workspace, Policy: p.Name, Team: p.Team, From: "ultra-a", To: "ultra-b"}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	cleared, silent := 0, 0
	for range rounds {
		got := string(d.handleFailoverClear(params).Result)
		if strings.Contains(got, "override cleared") {
			cleared++
			if !strings.Contains(got, "the removed override put") {
				silent++
			}
		}
	}
	close(stop)
	wg.Wait()
	if cleared == 0 || silent != 0 {
		t.Errorf("of %d clears that removed an override, %d did not describe it, want some clears and 0", cleared, silent)
	}
}
