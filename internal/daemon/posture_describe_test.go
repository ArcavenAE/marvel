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
		"resume on boot": {api.PostureSourceBoot, at, []string{"set by resume on boot", "since 2026-12-30T08:00:00Z"}},
		"nothing stored": {"", time.Time{}, []string{"set by: not recorded", "since: not recorded"}},
		"unknown source": {"gremlin", at, []string{"set by: not recorded"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := onlyType(t, holdConditions(t, nil, func(tm *api.Team) {
				tm.ConvergencePosture, tm.PostureSource, tm.PostureSetAt = api.PostureHold, tc.source, tc.at
			}), "Held")
			wantSaid(t, c, append(tc.want, "does not converge", "`marvel converge "+holdTeam+"`")...)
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

// The resume-on-boot setting is what it is now, with where it comes from.
func TestDescribeTeamSaysTheResumeOnBootSetting(t *testing.T) {
	on, off := true, false
	for name, tc := range map[string]struct {
		cluster, team, role *bool
		want                []string
	}{
		"default":       {nil, nil, nil, []string{"on", "from the default"}},
		"cluster on":    {&on, nil, nil, []string{"on", "from the cluster"}},
		"cluster lock":  {&off, &on, &on, []string{"off", "from the cluster"}},
		"team off":      {nil, &off, nil, []string{"off", "from the team"}},
		"role override": {nil, &off, &on, []string{"on", "from the team", "set per role: nightly on"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := onlyType(t, holdConditions(t, tc.cluster, func(tm *api.Team) {
				tm.ConvergencePosture, tm.ResumeOnBoot, tm.Roles[1].ResumeOnBoot = api.PostureHold, tc.team, tc.role
			}), "ResumeOnBoot")
			wantSaid(t, c, append(tc.want, "applies at the next boot")...)
			status := "True"
			if tc.want[0] == "off" {
				status = "False"
			}
			if c.Status != status || !strings.HasPrefix(c.Message, tc.want[0]+",") {
				t.Errorf("ResumeOnBoot = %+v, want status %s and %q first", c, status, tc.want[0])
			}
		})
	}
}

// A converging team with nothing withheld and the setting on says nothing new.
func TestDescribeTeamWithNothingToSayIsUnchanged(t *testing.T) {
	if got := holdConditions(t, nil, func(*api.Team) {}); len(got) != 0 {
		raw, _ := json.Marshal(got)
		t.Errorf("conditions = %s, want none", raw)
	}
}
