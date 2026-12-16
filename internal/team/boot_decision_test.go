package team

import (
	"slices"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// RB5 of docs/design/resume-on-boot.md section 3: the boot decision as a pure
// function. Each row names the section 2.3 condition it exercises; the reason
// is a constant, so a green that holds a team for the wrong condition fails.

var bootNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func boolp(b bool) *bool { return &b }

// runningBefore is a team the operator converged that was running at the last
// alive stamp: one role with a running row that had a pane, a stamp an hour old,
// the cluster on and a 7-day window. Every row below changes it.
func runningBefore() (bootSnapshot, resumeConfig) {
	stamp := bootNow.Add(-time.Hour)
	snap := bootSnapshot{
		Team: api.Team{
			Name: "crew", Workspace: "ws",
			ConvergencePosture: api.PostureConverge,
			PostureSource:      api.PostureSourceOperator,
			PostureSetAt:       stamp.Add(-48 * time.Hour),
			Roles:              []api.Role{{Name: "w"}},
		},
		AliveStamp: stamp,
		HaveStamp:  true,
		Seats: []bootSeat{{
			Role: "w", State: api.SessionRunning, PaneID: "%1",
			CreatedAt: stamp.Add(-30 * 24 * time.Hour),
		}},
	}
	return snap, resumeConfig{ClusterOn: true, Window: 7 * 24 * time.Hour}
}

// bootCase is one row: a change to the running-before team, and the decision it
// must get.
type bootCase struct {
	name         string
	mutate       func(s *bootSnapshot, c *resumeConfig)
	wantResume   bool
	wantReason   bootReason
	wantWithheld []string
}

func runBootCases(t *testing.T, cases []bootCase) {
	t.Helper()
	for _, tc := range cases {
		snap, cfg := runningBefore()
		tc.mutate(&snap, &cfg)
		got := resumeOnBoot(snap, cfg, bootNow)
		if got.Resume != tc.wantResume || got.Reason != tc.wantReason {
			t.Errorf("%s: got resume=%v reason=%q, want resume=%v reason=%q", tc.name, got.Resume, got.Reason, tc.wantResume, tc.wantReason)
			continue
		}
		gotW := slices.Clone(got.Withheld)
		slices.Sort(gotW)
		if !slices.Equal(gotW, tc.wantWithheld) {
			t.Errorf("%s: withheld = %v, want %v", tc.name, got.Withheld, tc.wantWithheld)
		}
	}
}

func TestResumeOnBootTable(t *testing.T) {
	t.Parallel()
	week := 7 * 24 * time.Hour
	cases := []bootCase{
		{"1 running before, setting on, store fresh", func(s *bootSnapshot, c *resumeConfig) {}, true, bootResume, nil},
		{"2 the same with the cluster setting off", func(s *bootSnapshot, c *resumeConfig) { c.ClusterOn = false }, false, bootSettingOff, nil},
		{"3 an operator hold", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ConvergencePosture = api.PostureHold
		}, false, bootNotRunning, nil},
		{"4 a hibernated team", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.Hibernate = &api.HibernateMark{State: api.HibernateHibernated}
		}, false, bootHibernated, nil},
		{"4b a team that is waking", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.Hibernate = &api.HibernateMark{State: api.HibernateWaking}
		}, false, bootHibernated, nil},
		{"5 a suspend record present", func(s *bootSnapshot, c *resumeConfig) { s.Suspended = true }, false, bootSuspended, nil},
		{"6 the alive stamp 30 days old", func(s *bootSnapshot, c *resumeConfig) {
			s.AliveStamp = bootNow.Add(-30 * 24 * time.Hour)
		}, false, bootStoreStale, nil},
		{"7 latest presence 10 days before the stamp", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = []bootSeat{{Role: "w", State: api.SessionRunning, CreatedAt: s.AliveStamp.Add(-10 * 24 * time.Hour)}}
		}, false, bootNotRecent, nil},
		{"8 scheduled headless roles, no heartbeats, latest run ended an hour before the stamp", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = []bootSeat{{Role: "w", State: api.SessionSucceeded, CreatedAt: s.AliveStamp.Add(-30 * 24 * time.Hour)}}
			s.Runs = []bootRun{{Role: "w", StartedAt: s.AliveStamp.Add(-90 * time.Minute), EndedAt: s.AliveStamp.Add(-time.Hour)}}
		}, true, bootResume, nil},
		{"9 a row whose pane survived adoption", func(s *bootSnapshot, c *resumeConfig) { s.PaneSurvived = true }, false, bootPaneSurvived, nil},
		{"10 unscheduled non-beating role created 30 days before, row running, fresh stamp", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = []bootSeat{{Role: "w", State: api.SessionRunning, PaneID: "%1", CreatedAt: s.AliveStamp.Add(-30 * 24 * time.Hour)}}
		}, true, bootResume, nil},
		{"11 the same role in crashloop-backoff, no heartbeat", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, PaneID: "%1", CreatedAt: s.AliveStamp.Add(-30 * 24 * time.Hour)}}
		}, false, bootNotRecent, nil},
		{"12 a role on under a cluster off, team sets nothing", func(s *bootSnapshot, c *resumeConfig) {
			c.ClusterOn = false
			s.Team.Roles = []api.Role{{Name: "w", ResumeOnBoot: boolp(true)}}
		}, false, bootSettingOff, nil},
		{"13 a role on under a team off, cluster on", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ResumeOnBoot = boolp(false)
			s.Team.Roles = []api.Role{{Name: "w", ResumeOnBoot: boolp(true)}}
		}, true, bootResume, nil},
		{"14 the team opted out in its manifest", func(s *bootSnapshot, c *resumeConfig) { s.Team.ResumeOnBoot = boolp(false) }, false, bootSettingOff, nil},
		{"15 every role opted out", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.Roles = []api.Role{{Name: "w", ResumeOnBoot: boolp(false)}, {Name: "x", ResumeOnBoot: boolp(false)}}
		}, false, bootSettingOff, nil},
		{"16 one role opted out under a team on", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ResumeOnBoot = boolp(true)
			s.Team.Roles = []api.Role{{Name: "w"}, {Name: "nightly", ResumeOnBoot: boolp(false)}}
		}, true, bootResume, []string{"nightly"}},
		{"17 one role on under a team off", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ResumeOnBoot = boolp(false)
			s.Team.Roles = []api.Role{{Name: "a"}, {Name: "w", ResumeOnBoot: boolp(true)}, {Name: "b"}}
		}, true, bootResume, []string{"a", "b"}},
		{"18 a start hold carrying a prior operator converge", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ConvergencePosture = api.PostureHold
			s.Team.PostureSource = api.PostureSourceStart
			s.Team.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, Source: api.PostureSourceOperator, SetAt: s.AliveStamp}
		}, true, bootResume, nil},
		{"19 a start hold carrying a prior operator hold", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ConvergencePosture = api.PostureHold
			s.Team.PostureSource = api.PostureSourceStart
			s.Team.PriorPosture = &api.PriorPosture{Posture: api.PostureHold, Source: api.PostureSourceOperator, SetAt: s.AliveStamp}
		}, false, bootNotRunning, nil},
		{"20 a start hold with no prior", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ConvergencePosture = api.PostureHold
			s.Team.PostureSource = api.PostureSourceStart
		}, false, bootNotRunning, nil},
		{"21 a start converge with no prior", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.PostureSource = api.PostureSourceStart
		}, true, bootResume, nil},
		{"22 a start hold carrying a prior boot converge", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ConvergencePosture = api.PostureHold
			s.Team.PostureSource = api.PostureSourceStart
			s.Team.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, Source: api.PostureSourceBoot, SetAt: s.AliveStamp}
		}, true, bootResume, nil},
		{"23 no alive stamp at all", func(s *bootSnapshot, c *resumeConfig) { s.HaveStamp = false; s.AliveStamp = time.Time{} }, false, bootStoreStale, nil},
		{"24a a stamp exactly one window old is fresh", func(s *bootSnapshot, c *resumeConfig) {
			s.AliveStamp = bootNow.Add(-week)
			s.Seats = []bootSeat{{Role: "w", State: api.SessionRunning, PaneID: "%1", CreatedAt: s.AliveStamp.Add(-time.Hour)}}
		}, true, bootResume, nil},
		{"24b a stamp one second past the window is stale", func(s *bootSnapshot, c *resumeConfig) {
			s.AliveStamp = bootNow.Add(-week - time.Second)
		}, false, bootStoreStale, nil},
		{"24c presence exactly one window before the stamp is recent", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, CreatedAt: s.AliveStamp.Add(-week)}}
		}, true, bootResume, nil},
		{"24d presence one second past the window before the stamp is not", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, CreatedAt: s.AliveStamp.Add(-week - time.Second)}}
		}, false, bootNotRecent, nil},
		{"25 hibernated and a stale store: the first condition is named", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.Hibernate = &api.HibernateMark{State: api.HibernateHibernated}
			s.AliveStamp = bootNow.Add(-30 * 24 * time.Hour)
		}, false, bootHibernated, nil},
		{"25b a surviving pane and the setting off: the pane is named", func(s *bootSnapshot, c *resumeConfig) {
			s.PaneSurvived = true
			c.ClusterOn = false
		}, false, bootPaneSurvived, nil},
		{"26a presence is measured from the stamp, not from now (resumes)", func(s *bootSnapshot, c *resumeConfig) {
			s.AliveStamp = bootNow.Add(-3 * 24 * time.Hour)
			s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, CreatedAt: s.AliveStamp.Add(-6 * 24 * time.Hour)}}
		}, true, bootResume, nil},
		{"26b presence 8 days before the stamp holds", func(s *bootSnapshot, c *resumeConfig) {
			s.AliveStamp = bootNow.Add(-3 * 24 * time.Hour)
			s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, CreatedAt: s.AliveStamp.Add(-8 * 24 * time.Hour)}}
		}, false, bootNotRecent, nil},
		{"27 a start hold carrying a prior converge with no source (a team from before RB1)", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ConvergencePosture = api.PostureHold
			s.Team.PostureSource = api.PostureSourceStart
			s.Team.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, SetAt: s.AliveStamp}
		}, true, bootResume, nil},
		{"28 a converge with no source and no prior (a team from before RB1)", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.PostureSource = ""
		}, true, bootResume, nil},
	}
	runBootCases(t, cases)
}

// Design rules that the table above does not pin on its own (the Red Gate's
// gaps G1 to G6): the window comes from the config, a heartbeat counts, a run
// still in progress counts, a pending row counts only by heartbeat and creation,
// the prior is read only after a start, and the conditions are checked in
// order.
func TestResumeOnBootGaps(t *testing.T) {
	t.Parallel()
	day := 24 * time.Hour
	oldBackoff := func(s *bootSnapshot, hb time.Time) {
		s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, PaneID: "%1", CreatedAt: s.AliveStamp.Add(-30 * day), LastHeartbeat: hb}}
	}
	// allSixFail breaks every condition at once: no role has the setting, a
	// suspend record exists, the team is hibernated, the posture is an operator
	// hold, the stamp is 30 days old, and the only presence is older still.
	allSixFail := func(s *bootSnapshot) {
		s.Team.Roles = []api.Role{{Name: "w", ResumeOnBoot: boolp(false)}}
		s.Suspended = true
		s.Team.Hibernate = &api.HibernateMark{State: api.HibernateHibernated}
		s.Team.ConvergencePosture = api.PostureHold
		s.AliveStamp = bootNow.Add(-30 * day)
		s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, CreatedAt: s.AliveStamp.Add(-30 * day)}}
	}
	fixSetting := func(s *bootSnapshot, c *resumeConfig) { s.Team.Roles = []api.Role{{Name: "w"}} }
	fixSuspend := func(s *bootSnapshot, c *resumeConfig) { s.Suspended = false }
	fixHibernate := func(s *bootSnapshot, c *resumeConfig) { s.Team.Hibernate = nil }
	fixPosture := func(s *bootSnapshot, c *resumeConfig) { s.Team.ConvergencePosture = api.PostureConverge }
	fixStamp := func(s *bootSnapshot) { s.AliveStamp = bootNow.Add(-time.Hour) }
	peeled := func(fixes ...func(*bootSnapshot, *resumeConfig)) func(*bootSnapshot, *resumeConfig) {
		return func(s *bootSnapshot, c *resumeConfig) {
			allSixFail(s)
			for _, f := range fixes {
				f(s, c)
			}
		}
	}
	// With the stamp fixed the old presence stays 30 days before the new stamp,
	// so only condition 6 is left.
	peelStamp := func(s *bootSnapshot, _ *resumeConfig) {
		fixStamp(s)
		s.Seats[0].CreatedAt = s.AliveStamp.Add(-30 * day)
	}
	cases := []bootCase{
		// G1: the window comes from the config.
		{"G1a a 24h window: a 30h-old stamp is stale", func(s *bootSnapshot, c *resumeConfig) {
			c.Window = 24 * time.Hour
			s.AliveStamp = bootNow.Add(-30 * time.Hour)
		}, false, bootStoreStale, nil},
		{"G1b a 24h window: presence 30h before a fresh stamp is not recent", func(s *bootSnapshot, c *resumeConfig) {
			c.Window = 24 * time.Hour
			s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, CreatedAt: s.AliveStamp.Add(-30 * time.Hour)}}
		}, false, bootNotRecent, nil},
		{"G1c a 14d window: a 10-day-old stamp is fresh", func(s *bootSnapshot, c *resumeConfig) {
			c.Window = 14 * day
			s.AliveStamp = bootNow.Add(-10 * day)
			s.Seats = []bootSeat{{Role: "w", State: api.SessionRunning, PaneID: "%1", CreatedAt: s.AliveStamp.Add(-time.Hour)}}
		}, true, bootResume, nil},
		{"G1d a 14d window: presence 10 days before a fresh stamp is recent", func(s *bootSnapshot, c *resumeConfig) {
			c.Window = 14 * day
			s.Seats = []bootSeat{{Role: "w", State: api.SessionCrashLoopBackOff, CreatedAt: s.AliveStamp.Add(-10 * day)}}
		}, true, bootResume, nil},
		// G2: a heartbeat is presence.
		{"G2a crashloop-backoff, created long ago, heartbeat an hour before the stamp", func(s *bootSnapshot, c *resumeConfig) {
			oldBackoff(s, s.AliveStamp.Add(-time.Hour))
		}, true, bootResume, nil},
		{"G2b the same with the heartbeat 10 days before the stamp", func(s *bootSnapshot, c *resumeConfig) {
			oldBackoff(s, s.AliveStamp.Add(-10*day))
		}, false, bootNotRecent, nil},
		// G3: a run that has started and not ended is presence.
		{"G3 a run in progress: a recent start and no end", func(s *bootSnapshot, c *resumeConfig) {
			oldBackoff(s, time.Time{})
			s.Runs = []bootRun{{Role: "w", StartedAt: s.AliveStamp.Add(-time.Hour)}}
		}, true, bootResume, nil},
		// G3b: a finished run is placed by its end, not its start.
		{"G3b a run started 10 days before the stamp and ended an hour before it", func(s *bootSnapshot, c *resumeConfig) {
			oldBackoff(s, time.Time{})
			s.Runs = []bootRun{{Role: "w", StartedAt: s.AliveStamp.Add(-10 * day), EndedAt: s.AliveStamp.Add(-time.Hour)}}
		}, true, bootResume, nil},
		// 23b: no stamp is no stamp, whatever time the field holds.
		{"23b no stamp recorded, with a fresh time in the field", func(s *bootSnapshot, c *resumeConfig) {
			s.HaveStamp = false
		}, false, bootStoreStale, nil},
		// An empty team: no row and no run is no presence.
		{"G7 a team with no seats and no runs, fresh stamp", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = nil
			s.Runs = nil
		}, false, bootNotRecent, nil},
		// G8: a stamp later than now (the host clock was set back) cannot be aged,
		// so the store is not fresh (docs/design/resume-on-boot.md section 2.3).
		{"G8a an alive stamp one second in the future holds on condition 5", func(s *bootSnapshot, c *resumeConfig) {
			s.AliveStamp = bootNow.Add(time.Second)
		}, false, bootStoreStale, nil},
		{"G8b an alive stamp exactly now is fresh", func(s *bootSnapshot, c *resumeConfig) {
			s.AliveStamp = bootNow
		}, true, bootResume, nil},
		// G4: a pending row with a pane counts only by heartbeat and creation.
		{"G4 pending with a pane and an old creation time", func(s *bootSnapshot, c *resumeConfig) {
			s.Seats = []bootSeat{{Role: "w", State: api.SessionPending, PaneID: "%1", CreatedAt: s.AliveStamp.Add(-30 * day)}}
		}, false, bootNotRecent, nil},
		// G5: the prior is read only when the persisted source is start.
		{"G5a an operator hold with a stray prior converge stays held", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.ConvergencePosture = api.PostureHold
			s.Team.PostureSource = api.PostureSourceOperator
			s.Team.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, Source: api.PostureSourceOperator, SetAt: s.AliveStamp}
		}, false, bootNotRunning, nil},
		{"G5b a converge from boot with a prior hold resumes", func(s *bootSnapshot, c *resumeConfig) {
			s.Team.PostureSource = api.PostureSourceBoot
			s.Team.PriorPosture = &api.PriorPosture{Posture: api.PostureHold, Source: api.PostureSourceOperator, SetAt: s.AliveStamp}
		}, true, bootResume, nil},
		// G6: the conditions are checked in order, peeled one at a time.
		{"G6a all six fail: condition 1 is named", peeled(), false, bootSettingOff, nil},
		{"G6b conditions 2 to 6 fail: condition 2", peeled(fixSetting), false, bootSuspended, nil},
		{"G6c conditions 3 to 6 fail: condition 3", peeled(fixSetting, fixSuspend), false, bootHibernated, nil},
		{"G6d conditions 4 to 6 fail: condition 4", peeled(fixSetting, fixSuspend, fixHibernate), false, bootNotRunning, nil},
		{"G6e conditions 5 and 6 fail: condition 5", peeled(fixSetting, fixSuspend, fixHibernate, fixPosture), false, bootStoreStale, nil},
		{"G6f only condition 6 fails: condition 6", peeled(fixSetting, fixSuspend, fixHibernate, fixPosture, peelStamp), false, bootNotRecent, nil},
	}
	runBootCases(t, cases)
}
