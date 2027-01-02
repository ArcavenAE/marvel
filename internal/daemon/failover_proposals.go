package daemon

import (
	"fmt"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// failoverProposals are the policies whose last evaluation stands at
// "propose: failover", for the executor. A failback is a person's to carry out.
func (d *Daemon) failoverProposals() []failoverProposal {
	e := d.failoverEval
	if e == nil {
		return nil
	}
	policies := d.store.ListFailovers()
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []failoverProposal
	for _, p := range policies {
		st, ok := e.policies[p.Key()]
		if !ok || !p.Enabled || st.evaluation == nil || st.evaluation.Decision != api.DecisionPropose+": failover" {
			continue
		}
		ev := st.evaluation
		why := ev.Detail
		if ev.Percent != nil {
			why = fmt.Sprintf("%s of %s at %.0f percent", p.Window, ev.From, *ev.Percent)
		}
		reading := &moveReading{Account: ev.From, Window: p.Window, Percent: ev.Percent, ResetsAt: recordTime(ev.ResetsAt), ObservedAt: recordTime(ev.ReadAt)}
		for _, a := range d.store.ListAccounts() {
			if a.Name == ev.From && d.accounts != nil {
				got, _ := d.accounts.Reading(a.AccountKey(), ev.At)
				reading.Session = got.Session
			}
		}
		out = append(out, failoverProposal{Policy: p, From: ev.From, To: ev.To, Why: why, ResetsAt: ev.ResetsAt, Reading: reading})
	}
	return out
}

// recordTime is a time as a record shows it, or "" when there is none.
func recordTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
