package api

import "testing"

// Added cases for the role-by-role override.

func partMoved() *FailoverOverride {
	return &FailoverOverride{Workspace: "demo", Policy: "p", Team: "alpha", Roles: []string{"builder"}, Pending: []string{"helper"}, From: "one", To: "two"}
}

func TestAStoredOverrideDoesNotShareItsPendingRoles(t *testing.T) {
	t.Parallel()
	s, _ := applied(t, twoRoles+movePolicy)
	o := partMoved()
	if err := s.PutFailoverOverride(o); err != nil {
		t.Fatal(err)
	}
	o.Pending[0] = "writer"
	if got := s.ListFailoverOverrides()[0].Pending[0]; got != "helper" {
		t.Fatalf("pending = %q after the caller changed its copy, want helper", got)
	}
	s.ListFailoverOverrides()[0].Pending[0] = "reader"
	if got := s.ListFailoverOverrides()[0].Pending[0]; got != "helper" {
		t.Errorf("pending = %q after a reader changed its copy, want helper", got)
	}
}

// A pending role is on its prior account, so a move of that role onto that
// account changes nothing. Which refusal says so is not asked.
func TestAMoveIsJudgedByTheAccountAPendingRoleIsOn(t *testing.T) {
	t.Parallel()
	s, p := applied(t, twoRoles+movePolicy)
	editTeam(t, s, func(live *Team) {
		live.Roles[1].Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/one"}
	})
	if err := s.PutFailoverOverride(partMoved()); err != nil {
		t.Fatal(err)
	}
	p.Roles = []string{"helper"}
	if err := s.FailoverMoveRefusal(p, "two", "one"); err == nil {
		t.Error("helper, still on one, may be moved from two to one; want a refusal")
	}
}
