package main

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/team"
)

func twoTeamPlans() []team.RolePlan {
	return []team.RolePlan{
		{Workspace: "aae", Team: "reviewer", Role: "lead", Action: team.RoleSteady},
		{Workspace: "aae", Team: "ops", Role: "supervisor", Action: team.RoleSteady},
		{Workspace: "aae", Team: "ops", Role: "architect", Action: team.RoleSteady},
	}
}

// A filter that matches nothing is an error that names the filter and the teams
// there are, not a statement that the cluster has nothing to plan.
func TestPlanFilterThatMatchesNothingIsAnError(t *testing.T) {
	for _, filter := range []string{"nosuchteam", "aae/nosuchteam", "ops/architect"} {
		t.Run(filter, func(t *testing.T) {
			out, err := planOutput(twoTeamPlans(), filter)
			if err == nil {
				t.Fatalf("no error; printed %q", out)
			}
			msg := err.Error()
			for _, want := range []string{`"` + filter + `"`, "aae/ops, aae/reviewer", "mid-shift"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not carry %q", msg, want)
				}
			}
			if strings.Contains(msg, "marvel work") {
				t.Errorf("error %q points a name at marvel work", msg)
			}
		})
	}
}

// A manifest path is the natural mistake: marvel work takes one.
func TestPlanFilterThatLooksLikeAPathPointsAtMarvelWork(t *testing.T) {
	for _, filter := range []string{"/tmp/ops.toml", "./ops.yaml", "~/.marvel/manifests/ops", "ops.yml", "teams/mokuzai/arcaven"} {
		t.Run(filter, func(t *testing.T) {
			out, err := planOutput(twoTeamPlans(), filter)
			if err == nil {
				t.Fatalf("no error; printed %q", out)
			}
			if !strings.Contains(err.Error(), "marvel work") {
				t.Errorf("error %q does not point at marvel work", err)
			}
		})
	}
}

// The guards: a match prints its table, and a cluster with nothing to plan
// keeps its sentence and no error, filtered or not.
func TestPlanOutputKeepsMatchesAndTheEmptyCluster(t *testing.T) {
	for _, filter := range []string{"", "ops", "aae", "aae/ops"} {
		out, err := planOutput(twoTeamPlans(), filter)
		if err != nil || !strings.Contains(out, "supervisor") {
			t.Errorf("filter %q: out %q err %v, want the ops rows", filter, out, err)
		}
	}
	for _, filter := range []string{"", "ops", "./ops.yaml"} {
		out, err := planOutput(nil, filter)
		if err != nil || !strings.Contains(out, "no teams to plan") {
			t.Errorf("filter %q on an empty cluster: out %q err %v, want the sentence", filter, out, err)
		}
	}
}
