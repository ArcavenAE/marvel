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

func TestResumeOnBootTable(t *testing.T) {
	t.Parallel()
	week := 7 * 24 * time.Hour
	cases := []struct {
		name         string
		mutate       func(s *bootSnapshot, c *resumeConfig)
		wantResume   bool
		wantReason   bootReason
		wantWithheld []string
	}{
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
