package team

import (
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// BootConfig is what the daemon's start reads from the cluster to decide which
// cold teams resume (docs/design/resume-on-boot.md sections 2.2 and 2.5, RB6).
type BootConfig struct {
	// ClusterOn is the cluster's resume_on_boot setting, already defaulted.
	ClusterOn bool
	// Window is the bound of conditions 5 and 6.
	Window time.Duration
}

// StartCold is the daemon's boot sequence after adoption (RB6): read a snapshot
// of every team before anything is reaped, decide which cold teams resume,
// reap the dead panes, hold what is cold (InitConvergencePosture), then set each
// resumed team to converge from boot. It replaces the daemon's two calls,
// RefreshLiveness then InitConvergencePosture. The decision comes first because
// the reap and the hold both rewrite what the decision reads.
//
// The boot reap charges and freezes nothing for a resumed team: a seat a reboot
// took is not a crash of that seat (section 2.4). A team the decision holds is
// charged exactly as before.
//
// A resumed team spawns nothing here: the reconcile loop does that on its next
// tick, through admission, budgets and every other spawn check, unchanged.
//
// Takes c.mu through the calls it makes; must not be called by a caller
// already holding it.
func (c *Controller) StartCold(cfg BootConfig) error {
	decisions := c.decideBoot(cfg)
	// The reap skips the charge for exactly the teams the decision resumes, and
	// only in this call (section 2.2 step 3).
	skip := make(map[string]bool, len(decisions))
	for key := range decisions {
		skip[key] = true
	}
	c.RefreshLiveness(skip)
	if err := c.InitConvergencePosture(); err != nil {
		return err
	}
	keys := make([]string, 0, len(decisions))
	for key := range decisions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		c.resumeTeam(key, decisions[key])
	}
	return nil
}

// decideBoot snapshots and decides for every team, before the reap. It returns
// only the teams that resume. A team another condition holds is logged, once,
// with the first condition that failed (section 2.3).
func (c *Controller) decideBoot(cfg BootConfig) map[string]bootDecision {
	out := make(map[string]bootDecision)
	now := c.nowUTC()
	survivors := map[string]bool{}
	var err error
	if c.sessMgr != nil {
		survivors, err = c.sessMgr.SurvivingPanes()
	}
	if err != nil {
		// A tmux outage cannot tell a lost pane from a living one, so nothing
		// resumes: the money-safe answer is hold.
		log.Printf("resume on boot: no team resumes, pane survival is unknown: %v", err)
		return out
	}
	stamp, haveStamp, serr := c.store.AliveStamp()
	if serr != nil {
		log.Printf("resume on boot: no team resumes, the alive stamp is unreadable: %v", serr)
		return out
	}
	suspended := c.Suspended != nil && c.Suspended()
	rc := resumeConfig(cfg)
	for _, t := range c.store.ListTeams() {
		snap := bootSnapshot{
			Team:       t,
			Suspended:  suspended,
			AliveStamp: stamp,
			HaveStamp:  haveStamp,
			Runs:       c.bootRunsOf(t),
		}
		for _, s := range c.store.ListSessionsByTeam(t.Workspace, t.Name) {
			snap.Seats = append(snap.Seats, bootSeat{
				Role: s.Role, State: s.State, PaneID: s.PaneID,
				LastHeartbeat: s.LastHeartbeat, CreatedAt: s.CreatedAt,
			})
			if survivors[s.Key()] {
				snap.PaneSurvived = true
			}
		}
		// A row adoption removed for want of a pane still shows the team was
		// there.
		if c.sessMgr != nil {
			for _, s := range c.sessMgr.RemovedAtStart() {
				if s.Workspace == t.Workspace && s.Team == t.Name {
					snap.Seats = append(snap.Seats, bootSeat{
						Role: s.Role, State: s.State,
						LastHeartbeat: s.LastHeartbeat, CreatedAt: s.CreatedAt,
					})
				}
			}
		}
		d := resumeOnBoot(snap, rc, now)
		if d.Resume {
			out[t.Key()] = d
			continue
		}
		if d.Reason != bootPaneSurvived {
			log.Printf("resume on boot: team %s held: %s", t.Key(), d.Reason)
		}
	}
	return out
}

// resumeTeam sets one resumed team to converge from boot and announces it. It
// writes nothing for a team that is no longer cold: a seat that came up between
// the snapshot and here would have made InitConvergencePosture converge the team
// already, and that derivation stays the writer.
func (c *Controller) resumeTeam(key string, d bootDecision) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.store.GetTeam(key)
	if err != nil {
		return
	}
	if api.CountAlive(c.store.ListSessionsByTeam(t.Workspace, t.Name)) > 0 {
		return
	}
	now := c.nowUTC()
	if err := c.store.UpdateTeam(key, func(live *api.Team) error {
		live.ConvergencePosture = api.PostureConverge
		live.PostureSource = api.PostureSourceBoot
		live.PostureSetAt = now
		// The boot writer clears the prior: converge is the operator's fact
		// restored, so there is nothing left to carry (section 2.1).
		live.PriorPosture = nil
		live.BootWithheld = slices.Clone(d.Withheld)
		return nil
	}); err != nil {
		log.Printf("resume on boot: team %s: %v", key, err)
		return
	}
	msg := "resumed on boot"
	if len(d.Withheld) > 0 {
		msg += "; roles withheld: " + strings.Join(d.Withheld, ", ")
	}
	log.Printf("resume on boot: team %s converges (%s)", key, msg)
	events.Emit(c.Events, events.Event{
		Kind:      events.KindTeamResumedOnBoot,
		Workspace: t.Workspace,
		Team:      t.Name,
		Message:   msg,
	})
}

// bootRunsOf lists the runs the decision reads for one team: the history of
// each scheduled role's schedule status (section 2.3 condition 6). A status the
// store still holds for a role that no longer carries a schedule is not a run
// of the team, so the builder drops it.
func (c *Controller) bootRunsOf(t api.Team) []bootRun {
	var out []bootRun
	for i := range t.Roles {
		role := &t.Roles[i]
		if role.Schedule == nil {
			continue
		}
		st, ok := c.store.GetScheduleStatus(fmt.Sprintf("%s/%s/%s", t.Workspace, t.Name, role.Name))
		if !ok {
			continue
		}
		for _, r := range st.History {
			out = append(out, bootRun{Role: role.Name, StartedAt: r.StartedAt, EndedAt: r.EndedAt})
		}
	}
	return out
}
