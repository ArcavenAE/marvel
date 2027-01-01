package api

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Added cases for the override clear hands back and the account of each role.

func TestClearHandsBackTheWholeOverride(t *testing.T) {
	t.Parallel()
	s, _ := applied(t, twoRoles+threeAccountPolicy)
	o := FailoverOverride{Workspace: "demo", Policy: "p", Team: "alpha", Roles: []string{"builder"}, From: "one", To: "two", ResetAt: time.Now().Add(time.Hour).UTC()}
	if err := s.PutFailoverOverride(&o); err != nil {
		t.Fatal(err)
	}
	removed, _, err := s.ClearFailover("demo", "p")
	if err != nil || removed == nil {
		t.Fatalf("clear = %+v, %v, want the override", removed, err)
	}
	if !slices.Equal(removed.Roles, o.Roles) || !removed.ResetAt.Equal(o.ResetAt) {
		t.Errorf("removed = %+v, want %+v", removed, o)
	}
}

// An override that could not be removed is not said to be.
func TestAnOverrideThatCannotBeRemovedIsNotHandedBack(t *testing.T) {
	t.Parallel()
	s, _, _ := onDisk(t)
	putOverride(t, s, "p")
	s.failWrite = func() error { return errors.New("disk full") }
	removed, ended, err := s.ClearFailover("demo", "p")
	s.failWrite = nil
	if err == nil || removed != nil || ended {
		t.Errorf("clear = %+v, %v, %v, want nothing removed and an error", removed, ended, err)
	}
	if got := s.ListFailoverOverrides(); len(got) != 1 {
		t.Errorf("overrides = %+v, want the one still there", got)
	}
}

// With no override there is nothing to clear, so the refusal does not send a
// person to clear it.
func TestARefusalWithNoOverrideDoesNotAdviseClear(t *testing.T) {
	t.Parallel()
	s, p := applied(t, movable+threeAccountPolicy)
	err := s.FailoverMoveRefusal(p, "two", "three")
	if err == nil || strings.Contains(err.Error(), "failover clear") {
		t.Errorf("two to three: err = %v, want a refusal that does not say to clear", err)
	}
}
