package team

import (
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// BootConfig is what the daemon's start reads from the cluster to decide which
// cold teams resume (docs/design/resume-on-boot.md sections 2.2 and 2.5, RB6).
type BootConfig struct {
	// ClusterOn is the cluster's resume_on_boot setting, already defaulted.
	ClusterOn bool
	// Window is the bound of conditions 5 and 6.
	Window time.Duration
}

// StartCold is the daemon's boot sequence after adoption: snapshot every team,
// decide which cold teams resume, reap the dead panes, hold what is cold, then
// set each resumed team to converge from boot. It replaces the daemon's two
// calls, RefreshLiveness then InitConvergencePosture (RB6).
//
// Red stub: it still does the two calls and nothing else, so no team resumes.
func (c *Controller) StartCold(cfg BootConfig) error {
	_ = cfg
	c.RefreshLiveness()
	return c.InitConvergencePosture()
}

// bootRunsOf lists the runs the decision reads for one team: the history of
// each scheduled role's schedule status (section 2.3 condition 6). A status the
// store still holds for a role that no longer carries a schedule is not a run
// of the team, so the builder drops it.
//
// Red stub: it returns nothing.
func (c *Controller) bootRunsOf(t api.Team) []bootRun {
	_ = t
	return nil
}
