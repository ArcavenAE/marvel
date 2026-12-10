package team

import (
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The resume-on-boot decision (docs/design/resume-on-boot.md section 2.3, RB5):
// a pure function from a snapshot of one team to "resume it, or hold it, and
// why". It reads no store, no clock and no tmux; the daemon builds the snapshot
// (RB6) and acts on the answer.

// bootReason names why a team resumed or stayed held. A held team's reason is
// the first condition of section 2.3 that failed, in the order the function
// checks them.
type bootReason string

const (
	// bootResume: every condition held.
	bootResume bootReason = "resume"
	// bootPaneSurvived: a seat's pane survived adoption, so the team is
	// maintained, not cold. It is not boot-eligible.
	bootPaneSurvived bootReason = "pane-survived"
	// bootSettingOff (condition 1): no role of the team has the setting on.
	bootSettingOff bootReason = "cond1-setting-off"
	// bootSuspended (condition 2): a suspend record exists.
	bootSuspended bootReason = "cond2-suspended"
	// bootHibernated (condition 3): the team has a hibernate mark, in either
	// state.
	bootHibernated bootReason = "cond3-hibernated"
	// bootNotRunning (condition 4): the effective posture is not converge.
	bootNotRunning bootReason = "cond4-not-running-before"
	// bootStoreStale (condition 5): the daemon's alive stamp is missing or
	// older than the window.
	bootStoreStale bootReason = "cond5-store-stale"
	// bootNotRecent (condition 6): the team's latest presence is more than the
	// window before the alive stamp.
	bootNotRecent bootReason = "cond6-not-recent"
)

// bootSeat is one session row of the team, as the snapshot found it before the
// boot reap.
type bootSeat struct {
	Role          string
	State         api.SessionState
	PaneID        string
	LastHeartbeat time.Time
	CreatedAt     time.Time
}

// bootRun is one run of a scheduled role, from the run history.
type bootRun struct {
	Role      string
	StartedAt time.Time
	EndedAt   time.Time
}

// bootSnapshot is everything the decision reads about one team.
type bootSnapshot struct {
	// Team carries the persisted posture, its source, the prior posture, the
	// hibernate mark, the setting and the roles.
	Team api.Team
	// Suspended is true when a suspend record exists.
	Suspended bool
	// AliveStamp is the daemon's last-alive stamp; HaveStamp is false when
	// there is none.
	AliveStamp time.Time
	HaveStamp  bool
	Seats      []bootSeat
	Runs       []bootRun
	// PaneSurvived is true when a row of the team still has a pane after
	// adoption.
	PaneSurvived bool
}

// resumeConfig is the cluster's setting and window.
type resumeConfig struct {
	ClusterOn bool
	Window    time.Duration
}

// bootDecision is the answer: whether to resume the team, why, and which roles
// to put on BootWithheld when it does.
type bootDecision struct {
	Resume   bool
	Reason   bootReason
	Withheld []string
}

// resumeOnBoot decides whether a cold team converges on boot
// (docs/design/resume-on-boot.md section 2.3). It checks, in this order: a
// surviving pane (the team is maintained, not cold, so it is not
// boot-eligible), then conditions 1 to 6, and names the first that fails.
//
// Two readings the design does not state outright, both pinned by the tests:
// "within the bound" is inclusive (a stamp or a presence exactly one window old
// is fresh), and the surviving-pane test comes before condition 1.
func resumeOnBoot(snap bootSnapshot, cfg resumeConfig, now time.Time) bootDecision {
	hold := func(r bootReason) bootDecision { return bootDecision{Reason: r} }

	if snap.PaneSurvived {
		return hold(bootPaneSurvived)
	}
	// 1. The setting is on for at least one role (section 2.5).
	if !snap.Team.ResumesOnBoot(cfg.ClusterOn) {
		return hold(bootSettingOff)
	}
	// 2. The cluster is not suspended.
	if snap.Suspended {
		return hold(bootSuspended)
	}
	// 3. The team is not hibernated, in either state.
	if snap.Team.Hibernate != nil {
		return hold(bootHibernated)
	}
	// 4. It was running before: the effective posture is converge. A hold the
	// start derivation wrote reads as the posture it overwrote (the prior), so
	// a reboot followed by a second restart keeps the fact. Only the posture
	// of the prior is read, never its source: a hold set by the operator stays
	// held because the prior carries hold.
	effective := snap.Team.Posture()
	if snap.Team.PostureSource == api.PostureSourceStart && snap.Team.PriorPosture != nil {
		effective = snap.Team.PriorPosture.Posture
	}
	if effective != api.PostureConverge {
		return hold(bootNotRunning)
	}
	// 5. The store is fresh: the alive stamp is within the window of now. A
	// stamp later than now (the host clock was set back) cannot be aged, so it
	// holds here too.
	if !snap.HaveStamp || snap.AliveStamp.After(now) || now.Sub(snap.AliveStamp) > cfg.Window {
		return hold(bootStoreStale)
	}
	// 6. The team was live near the end: its latest presence is within the
	// window of the alive stamp, not of now.
	if snap.AliveStamp.Sub(latestPresence(snap)) > cfg.Window {
		return hold(bootNotRecent)
	}

	d := bootDecision{Resume: true, Reason: bootResume}
	for i := range snap.Team.Roles {
		if !snap.Team.RoleResumesOnBoot(&snap.Team.Roles[i], cfg.ClusterOn) {
			d.Withheld = append(d.Withheld, snap.Team.Roles[i].Name)
		}
	}
	return d
}

// latestPresence is the latest time any row or run of the team shows it was
// there (section 2.3 condition 6): a heartbeat, a creation time, a run's start
// or end, and, for a row still running with a pane recorded, the alive stamp
// itself, since the reap would have taken the row had its pane been gone a
// tick earlier. Only a running row counts that way; a pending or
// crashloop-backoff row counts by heartbeat and creation alone.
func latestPresence(snap bootSnapshot) time.Time {
	var latest time.Time
	note := func(t time.Time) {
		if t.After(latest) {
			latest = t
		}
	}
	for _, seat := range snap.Seats {
		note(seat.LastHeartbeat)
		note(seat.CreatedAt)
		if seat.State == api.SessionRunning && seat.PaneID != "" {
			note(snap.AliveStamp)
		}
	}
	for _, run := range snap.Runs {
		note(run.StartedAt)
		note(run.EndedAt)
	}
	return latest
}
