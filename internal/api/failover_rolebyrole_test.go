package api

import "testing"

// The override of a move in progress names the roles already shifted and the
// account the rest stay on (design section 5.1).

func TestARoleNotYetMovedStaysOnItsOwnAccount(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		o             FailoverOverride
		role, account string
	}{
		"moved":                    {FailoverOverride{Roles: []string{"builder"}, Pending: []string{"helper"}, To: "two"}, "builder", "two"},
		"pending, no prior":        {FailoverOverride{Roles: []string{"builder"}, Pending: []string{"helper"}, To: "two"}, "helper", ""},
		"pending, prior account":   {FailoverOverride{Roles: []string{"builder"}, Pending: []string{"helper"}, To: "three", Prior: "two"}, "helper", "two"},
		"nothing moved yet":        {FailoverOverride{Pending: []string{"builder", "helper"}, To: "two"}, "builder", ""},
		"outside the move's roles": {FailoverOverride{Roles: []string{"builder"}, Pending: []string{"helper"}, To: "two"}, "other", ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := applied(t, twoRoles+movePolicy)
			o := tc.o
			o.Workspace, o.Policy, o.Team, o.From = "demo", "p", "alpha", "one"
			if err := s.PutFailoverOverride(&o); err != nil {
				t.Fatal(err)
			}
			got, env := s.AccountForSeat("demo", "alpha", tc.role)
			want := map[string]string{"": "", "two": "/logins/two"}[tc.account]
			if got != tc.account || env["CLAUDE_CONFIG_DIR"] != want {
				t.Errorf("%s is on %q (%v), want %q", tc.role, got, env, tc.account)
			}
		})
	}
}

func TestAPendingRoleStillCountsAsAnotherPolicysOverride(t *testing.T) {
	t.Parallel()
	s, p := applied(t, twoRoles+movePolicy)
	if err := s.PutFailoverOverride(&FailoverOverride{Workspace: "demo", Policy: "q", Team: "alpha", Roles: []string{"builder"}, Pending: []string{"helper"}, From: "one", To: "two"}); err != nil {
		t.Fatal(err)
	}
	p.Roles = []string{"helper"}
	refused(t, s, p, "one", "two", "overrides role helper")
}

// A move that faulted part way and was cleared leaves seats on the target, so
// the same move is refused and the refusal says what to do.
func TestTheRefusalAfterAPartMoveSaysWhatToDo(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+movePolicy)
	seat := &Session{Workspace: "demo", Team: "alpha", Role: "builder", Name: "builder-g2-0", State: SessionRunning}
	if err := seat.SetHome(HomeFromAccount, "/logins/two"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(seat); err != nil {
		t.Fatal(err)
	}
	refused(t, s, p, "one", "two", "marvel shift demo/alpha --role builder")
}
