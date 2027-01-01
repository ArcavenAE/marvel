package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

const holdTeam = "holdws/squad"

// holdConditions is what describe team says about posture for one stored team,
// after mutate, on a cluster whose resume-on-boot setting is cluster.
func holdConditions(t *testing.T, cluster *bool, mutate func(*api.Team)) []roleCondition {
	t.Helper()
	d := newHandlerDaemon(t)
	d.bootCluster = &config.Cluster{ResumeOnBoot: cluster}
	team := &api.Team{
		Name: "squad", Workspace: "holdws", ConvergencePosture: api.PostureConverge,
		Roles: []api.Role{{Name: "worker", Replicas: 1}, {Name: "nightly", Replicas: 1}},
	}
	mutate(team)
	if err := d.store.CreateTeam(team); err != nil {
		t.Fatalf("create team: %v", err)
	}
	out, err := d.describeTeam(holdTeam)
	if err != nil {
		t.Fatal(err)
	}
	var got []roleCondition
	for _, c := range out.Conditions {
		if c.Type == "Held" || c.Type == "WithheldAtBoot" || c.Type == "ResumeOnBoot" {
			got = append(got, c)
		}
	}
	return got
}

func onlyType(t *testing.T, all []roleCondition, typ string) roleCondition {
	t.Helper()
	var found []roleCondition
	for _, c := range all {
		if c.Type == typ {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		t.Errorf("%s conditions = %+v, want one", typ, found)
		return roleCondition{}
	}
	return found[0]
}

func wantSaid(t *testing.T, c roleCondition, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(c.Message, p) {
			t.Errorf("%s message %q, want it to say %q", c.Type, c.Message, p)
		}
	}
}

// A held team says that it is held, who set that, since when and what lifts it.
func TestDescribeTeamSaysWhyItIsHeld(t *testing.T) {
	at := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		source api.PostureSource
		at     time.Time
		want   []string
	}{
		"operator":       {api.PostureSourceOperator, at, []string{"set by an operator command", "since 2026-12-30T08:00:00Z"}},
		"daemon start":   {api.PostureSourceStart, at, []string{"set by the daemon at start", "since 2026-12-30T08:00:00Z"}},
		"nothing stored": {"", time.Time{}, []string{"set by: not recorded", "since: not recorded"}},
		"unknown source": {"gremlin", at, []string{"set by: not recorded"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := onlyType(t, holdConditions(t, nil, func(tm *api.Team) {
				tm.ConvergencePosture, tm.PostureSource, tm.PostureSetAt = api.PostureHold, tc.source, tc.at
			}), "Held")
			wantSaid(t, c, append(tc.want, "with no live seat, nothing starts", "`marvel converge "+holdTeam+"`")...)
			if c.Status != "True" || !c.Since.Equal(tc.at) {
				t.Errorf("Held = %+v, want status True since %v", c, tc.at)
			}
		})
	}
}

// Roles a resume on boot left out are each named, the setting is shown, and a
// resumed team is not Held.
func TestDescribeTeamNamesRolesWithheldAtBoot(t *testing.T) {
	got := holdConditions(t, nil, func(tm *api.Team) {
		tm.PostureSource, tm.BootWithheld = api.PostureSourceBoot, []string{"worker", "nightly"}
	})
	var roles []string
	for _, c := range got {
		switch c.Type {
		case "Held":
			t.Errorf("a converging team reads held: %+v", c)
		case "WithheldAtBoot":
			roles = append(roles, c.Role)
			wantSaid(t, c, "`marvel converge "+holdTeam+"`")
		}
	}
	if strings.Join(roles, ",") != "worker,nightly" {
		t.Errorf("withheld roles = %v, want worker and nightly", roles)
	}
	if c := onlyType(t, got, "ResumeOnBoot"); c.Status != "True" {
		t.Errorf("ResumeOnBoot = %+v, want status True", c)
	}
}

// A converging team with the setting off says so, and is not Held.
func TestDescribeTeamSaysAnOffSettingOnAConvergingTeam(t *testing.T) {
	off := false
	got := holdConditions(t, nil, func(tm *api.Team) { tm.ResumeOnBoot = &off })
	if c := onlyType(t, got, "ResumeOnBoot"); c.Status != "False" {
		t.Errorf("ResumeOnBoot = %+v, want status False", c)
	}
	if len(got) != 1 {
		t.Errorf("conditions = %+v, want the setting alone", got)
	}
}

// The resume-on-boot line gives the team's own setting and its source, and names
// the roles that differ. Status is True only when every role resumes.
func TestDescribeTeamSaysTheResumeOnBootSetting(t *testing.T) {
	on, off := true, false
	for name, tc := range map[string]struct {
		cluster, team, worker, nightly *bool
		status                         string
		want                           []string
	}{
		"default":      {nil, nil, nil, nil, "True", []string{"on, from the default"}},
		"cluster on":   {&on, nil, nil, nil, "True", []string{"on, from the cluster"}},
		"cluster lock": {&off, &on, nil, &on, "False", []string{"off, from the cluster"}},
		"team off":     {nil, &off, nil, nil, "False", []string{"off, from the team"}},
		"one role on under a team off": {
			nil, &off, nil, &on, "False",
			[]string{"off, from the team", "on for: nightly", "off for: worker"},
		},
		"every role off, team unset": {
			nil, nil, &off, &off, "False",
			[]string{"on, from the default", "off for: worker, nightly"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := onlyType(t, holdConditions(t, tc.cluster, func(tm *api.Team) {
				tm.ConvergencePosture, tm.ResumeOnBoot = api.PostureHold, tc.team
				tm.Roles[0].ResumeOnBoot, tm.Roles[1].ResumeOnBoot = tc.worker, tc.nightly
			}), "ResumeOnBoot")
			wantSaid(t, c, append(tc.want, settingOnly, "the cluster value is the one read at daemon start")...)
			if strings.Contains(c.Message, "next boot") {
				t.Errorf("ResumeOnBoot message %q promises what a boot does", c.Message)
			}
			if c.Status != tc.status || !strings.HasPrefix(c.Message, tc.want[0]) {
				t.Errorf("ResumeOnBoot = %+v, want status %s and %q first", c, tc.status, tc.want[0])
			}
		})
	}
}

// A converging team with one role that would not come back says so.
func TestDescribeTeamNamesARoleThatWillNotResume(t *testing.T) {
	off := false
	got := holdConditions(t, nil, func(tm *api.Team) { tm.Roles[1].ResumeOnBoot = &off })
	c := onlyType(t, got, "ResumeOnBoot")
	wantSaid(t, c, "on, from the default", "on for: worker", "off for: nightly")
	if c.Status != "False" || len(got) != 1 {
		t.Errorf("conditions = %+v, want the setting alone with status False", got)
	}
}

// A converging team with nothing withheld and the setting on says nothing new.
func TestDescribeTeamWithNothingToSayIsUnchanged(t *testing.T) {
	if got := holdConditions(t, nil, func(*api.Team) {}); len(got) != 0 {
		raw, _ := json.Marshal(got)
		t.Errorf("conditions = %s, want none", raw)
	}
}

const settingOnly = "this is the setting only: a team held by an operator, hibernated or not recently running stays held"

// A hibernated team is lifted by wake, since converge refuses it. A waking
// team takes converge.
func TestDescribeTeamNamesWakeForAHibernatedTeam(t *testing.T) {
	for name, tc := range map[string]struct {
		state api.HibernateState
		want  string
		not   string
	}{
		"hibernated": {api.HibernateHibernated, "`marvel wake " + holdTeam + "`", "marvel converge"},
		"waking":     {api.HibernateWaking, "`marvel converge " + holdTeam + "`", "marvel wake"},
	} {
		t.Run(name, func(t *testing.T) {
			got := holdConditions(t, nil, func(tm *api.Team) {
				tm.ConvergencePosture, tm.PostureSource = api.PostureHold, api.PostureSourceOperator
				tm.BootWithheld = []string{"worker"}
				tm.Hibernate = &api.HibernateMark{State: tc.state}
			})
			for _, typ := range []string{"Held", "WithheldAtBoot"} {
				c := onlyType(t, got, typ)
				wantSaid(t, c, tc.want)
				if strings.Contains(c.Message, tc.not) {
					t.Errorf("%s message %q names %s", typ, c.Message, tc.not)
				}
			}
		})
	}
}

// Hold stops a cold start only, so a held team with a live seat is still
// maintained and the line must not say otherwise.
func TestDescribeTeamHeldWithALiveSeat(t *testing.T) {
	d := newHandlerDaemon(t)
	d.bootCluster = &config.Cluster{}
	if err := d.store.CreateTeam(&api.Team{
		Name: "squad", Workspace: "holdws", ConvergencePosture: api.PostureHold,
		Roles: []api.Role{{Name: "worker", Replicas: 2}},
	}); err != nil {
		t.Fatalf("create team: %v", err)
	}
	if err := d.store.CreateSession(&api.Session{
		Name: "squad-worker-g1-0", Workspace: "holdws", Team: "squad", Role: "worker", State: api.SessionRunning,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	out, err := d.describeTeam(holdTeam)
	if err != nil {
		t.Fatal(err)
	}
	c := onlyType(t, out.Conditions, "Held")
	wantSaid(t, c, "with no live seat, nothing starts")
	if strings.Contains(c.Message, "does not converge") {
		t.Errorf("Held message %q says a team with a live seat does not converge", c.Message)
	}
}

// A team with no roles resumes nothing, whatever its setting says.
func TestDescribeTeamWithNoRolesDoesNotResume(t *testing.T) {
	on, off := true, false
	for name, setting := range map[string]*bool{"unset": nil, "on": &on, "off": &off} {
		t.Run(name, func(t *testing.T) {
			c := onlyType(t, holdConditions(t, nil, func(tm *api.Team) {
				tm.Roles, tm.ResumeOnBoot = nil, setting
			}), "ResumeOnBoot")
			wantSaid(t, c, "no roles")
			if c.Status != "False" {
				t.Errorf("ResumeOnBoot = %+v, want status False", c)
			}
		})
	}
}

// A daemon that started suspended refuses converge and wake, so the line names
// resume first.
func TestDescribeTeamNamesResumeFirstOnASuspendedStart(t *testing.T) {
	for name, tc := range map[string]struct {
		mark *api.HibernateMark
		lift string
	}{
		"held":       {nil, "`marvel converge " + holdTeam + "`"},
		"hibernated": {&api.HibernateMark{State: api.HibernateHibernated}, "`marvel wake " + holdTeam + "`"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newHandlerDaemon(t)
			d.bootCluster = &config.Cluster{}
			d.suspendHeld.Store(true)
			if err := d.store.CreateTeam(&api.Team{
				Name: "squad", Workspace: "holdws", ConvergencePosture: api.PostureHold,
				BootWithheld: []string{"worker"}, Hibernate: tc.mark,
				Roles: []api.Role{{Name: "worker", Replicas: 1}},
			}); err != nil {
				t.Fatalf("create team: %v", err)
			}
			out, err := d.describeTeam(holdTeam)
			if err != nil {
				t.Fatal(err)
			}
			for _, typ := range []string{"Held", "WithheldAtBoot"} {
				wantSaid(t, onlyType(t, out.Conditions, typ), "`marvel resume`, then "+tc.lift)
			}
		})
	}
}
