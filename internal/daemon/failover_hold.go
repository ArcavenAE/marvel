package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// failover.hold, failover.release and failover.clear (I-1104 FO5, design
// sections 2.1 and 5.1). They change the store and the event ring and nothing
// else: no seat, login or team is touched. All three are local only, like
// team.hibernate.

// failoverTarget resolves the request to a policy ("workspace/name") or an
// account, and refuses a name the store does not hold. clear takes a policy
// only.
func (d *Daemon) failoverTarget(verb string, p daemonrpc.FailoverParams, accountOK bool) (kind, workspace, name string, err error) {
	switch {
	case p.Policy != "" && p.Account != "":
		return "", "", "", fmt.Errorf("failover %s: name a policy or an account, not both", verb)
	case p.Policy != "":
		ws, n, ok := strings.Cut(p.Policy, "/")
		if !ok || ws == "" || n == "" {
			return "", "", "", fmt.Errorf("failover %s: %q is not a policy; write workspace/name", verb, p.Policy)
		}
		for _, f := range d.store.ListFailovers() {
			if f.Workspace == ws && f.Name == n {
				return api.FailoverHoldPolicy, ws, n, nil
			}
		}
		return "", "", "", fmt.Errorf("failover %s: no policy %s", verb, p.Policy)
	case p.Account != "" && accountOK:
		for _, a := range d.store.ListAccounts() {
			if a.Name == p.Account {
				return api.FailoverHoldAccount, "", a.Name, nil
			}
		}
		return "", "", "", fmt.Errorf("failover %s: no account %s", verb, p.Account)
	case p.Account != "":
		return "", "", "", fmt.Errorf("failover %s: an override belongs to a policy; name one as workspace/name", verb)
	}
	return "", "", "", fmt.Errorf("failover %s: name a policy (workspace/name) or an account", verb)
}

func failoverLabel(kind, workspace, name string) string {
	if kind == api.FailoverHoldAccount {
		return "account " + name
	}
	return "policy " + workspace + "/" + name
}

func (d *Daemon) failoverParams(verb string, params json.RawMessage) (daemonrpc.FailoverParams, *daemonrpc.Response) {
	var p daemonrpc.FailoverParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return p, &daemonrpc.Response{Error: fmt.Sprintf("failover %s: bad params: %v", verb, err)}
		}
	}
	return p, nil
}

func (d *Daemon) handleFailoverHold(params json.RawMessage) daemonrpc.Response {
	p, bad := d.failoverParams("hold", params)
	if bad != nil {
		return *bad
	}
	kind, ws, name, err := d.failoverTarget("hold", p, true)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	by := p.By
	if by == "" {
		by = "unknown"
	}
	isNew, err := d.store.HoldFailover(api.FailoverHold{Kind: kind, Workspace: ws, Name: name, By: by, At: time.Now().UTC()})
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("failover hold: %v", err)}
	}
	label := failoverLabel(kind, ws, name)
	if !isNew {
		return respond(map[string]string{"state": label + " is already held"})
	}
	events.Emit(d.events, events.Event{
		Kind:      events.KindFailoverHeld,
		Severity:  events.SeverityInfo,
		Workspace: ws,
		Message:   fmt.Sprintf("%s held by %s", label, by),
	})
	return respond(map[string]string{"state": label + " held"})
}

func (d *Daemon) handleFailoverRelease(params json.RawMessage) daemonrpc.Response {
	p, bad := d.failoverParams("release", params)
	if bad != nil {
		return *bad
	}
	kind, ws, name, err := d.failoverTarget("release", p, true)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	label := failoverLabel(kind, ws, name)
	was, err := d.store.ReleaseFailover(kind, ws, name)
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("failover release: %v", err)}
	}
	if !was {
		return daemonrpc.Response{Error: fmt.Sprintf("failover release: %s is not held", label)}
	}
	events.Emit(d.events, events.Event{
		Kind:      events.KindFailoverReleased,
		Severity:  events.SeverityInfo,
		Workspace: ws,
		Message:   fmt.Sprintf("%s released", label),
	})
	return respond(map[string]string{"state": label + " released"})
}

// handleFailoverClear removes a policy's override record and ends a fault of
// its moves, keeping their records. It does not end a running move, changes no
// hold, policy or seat, and sends no event: design section 5.3 lists none.
func (d *Daemon) handleFailoverClear(params json.RawMessage) daemonrpc.Response {
	p, bad := d.failoverParams("clear", params)
	if bad != nil {
		return *bad
	}
	_, ws, name, err := d.failoverTarget("clear", p, false)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	for _, m := range d.store.ListFailoverMoves() {
		if m.Workspace == ws && m.Policy == name && m.State == api.FailoverMoveRunning {
			return daemonrpc.Response{Error: fmt.Sprintf("failover clear: policy %s/%s has a move running; clear does not end it", ws, name)}
		}
	}
	if err := d.store.UnknownFailoverMove(ws, name); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("failover clear: policy %s/%s: %v", ws, name, err)}
	}
	// Read before the override goes. Removed first, ended second: a daemon
	// stopped between the two leaves the fault, which blocks.
	where := d.failoverSeats(ws, name)
	was, err := d.store.ClearFailoverOverride(ws, name)
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("failover clear: %v", err)}
	}
	ended, err := d.store.EndFailoverFault(ws, name)
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("failover clear: %v", err)}
	}
	var did []string
	if was {
		did = append(did, "override cleared")
	}
	if ended {
		did = append(did, "fault ended")
	}
	if len(did) == 0 {
		return daemonrpc.Response{Error: fmt.Sprintf("failover clear: policy %s/%s has no override or fault", ws, name)}
	}
	return respond(map[string]string{"state": fmt.Sprintf("policy %s/%s %s%s", ws, name, strings.Join(did, ", "), where)})
}

// failoverSeats says which account each live seat of an overridden policy is
// on, by the override, or "" with no override.
func (d *Daemon) failoverSeats(ws, name string) string {
	var out strings.Builder
	for _, o := range d.store.ListFailoverOverrides() {
		if o.Workspace != ws || o.Policy != name {
			continue
		}
		for _, sess := range d.store.ListSessions() {
			if sess.Workspace != ws || sess.Team != o.Team || !sess.State.CountsAsAlive() {
				continue
			}
			if len(o.Roles) == 0 || slices.Contains(o.Roles, sess.Role) {
				fmt.Fprintf(&out, "; seat %s is on %s by the override and returns to %s at its next start", sess.Name, o.To, o.From)
			} else {
				fmt.Fprintf(&out, "; seat %s is on %s", sess.Name, o.From)
			}
		}
	}
	return out.String()
}
