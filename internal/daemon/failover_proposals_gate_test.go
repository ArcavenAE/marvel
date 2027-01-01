package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// What the daemon hands the executor. Only a standing "propose: failover" is a
// proposal to move: a failback is a person's to carry out, and a hold that
// names accounts is not one.

func TestOnlyAStandingFailoverIsHandedToTheExecutor(t *testing.T) {
	d := evalDaemon(t, nil, t.TempDir())
	foPolicy(t, d, func(p *api.Failover) { p.Mode = api.FailoverModeEnabled })
	over(t, d, foT0)
	got := d.failoverProposals()
	if len(got) != 1 {
		t.Fatalf("proposals = %+v, want the one that stands", got)
	}
	if p := got[0]; p.Policy.Key() != foKey || p.From != "ultra-a" || p.To != "ultra-b" || !p.ResetsAt.Equal(foT0.Add(72*time.Hour)) || !strings.Contains(p.Why, "95") {
		t.Errorf("proposal = %+v, want %s from ultra-a to ultra-b with the reading and its reset", p, foKey)
	}
	below(t, d, foT0.Add(time.Minute))
	if got := d.failoverProposals(); len(got) != 0 {
		t.Errorf("proposals = %+v once the primary is under the bar, want none", got)
	}
}

func TestAFailbackIsNotHandedToTheExecutor(t *testing.T) {
	d := evalDaemon(t, nil, t.TempDir())
	foPolicy(t, d, func(p *api.Failover) { p.Mode, p.FailbackMode = api.FailoverModeEnabled, api.FailbackAuto })
	if err := d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", From: "ultra-a", To: "ultra-b", ResetAt: foT0.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	d.evaluateFailovers(foT0)
	if got := foView(t, d).Decision; got != "propose: failback" {
		t.Fatalf("decision = %q, want propose: failback", got)
	}
	if got := d.failoverProposals(); len(got) != 0 {
		t.Errorf("proposals = %+v, want none for a failback", got)
	}
}
