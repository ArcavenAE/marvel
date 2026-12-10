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

// resumeOnBoot decides whether a cold team converges on boot.
//
// RB5 red: declared so the tests compile; it answers the zero decision until
// the green commit.
func resumeOnBoot(snap bootSnapshot, cfg resumeConfig, now time.Time) bootDecision {
	return bootDecision{}
}
