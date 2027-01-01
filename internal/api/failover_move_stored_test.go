package api

import (
	"strings"
	"testing"
	"time"
)

// The stored policy is judged, whatever copy is handed in.
func TestAMoveIsJudgedByTheStoredPolicy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*Failover)
		want   string
	}{
		"disabled since": {func(p *Failover) { p.Enabled = false }, "disabled"},
		"dry-run since":  {func(p *Failover) { p.Mode = FailoverModeDryRun }, "dry-run"},
		"narrowed since": {func(p *Failover) { p.Roles = []string{"helper"} }, "outside"},
		"relisted since": {func(p *Failover) { p.Accounts = []string{"one", "three"} }, "not in the policy's list"},
	} {
		s, _ := applied(t, twoRoles+movePolicy)
		stale := s.ListFailovers()[0]
		stale.Roles = []string{"builder"}
		allowed(t, s, stale, "one", "two")
		changed := s.ListFailovers()[0]
		tc.change(&changed)
		if err := s.PutFailover(&changed); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := s.FailoverMoveRefusal(stale, "one", "two"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want a refusal saying %q", name, err, tc.want)
		}
	}
}

// A copy that still says allow_no_handoff does not bring back a switch the
// stored policy no longer has.
func TestAllowNoHandoffIsReadFromTheStoredPolicyOnly(t *testing.T) {
	t.Parallel()
	s, p := movableStore(t)
	stale := p
	stale.AllowNoHandoff = true
	editTeam(t, s, func(tm *Team) { tm.Roles[0].Shift = nil })
	refused(t, s, stale, "one", "two", "handoff")
}

// clear ends a fault only. A state this release does not know may be a move a
// newer release has running.
func TestEndingAFaultLeavesAnUnknownStateAlone(t *testing.T) {
	t.Parallel()
	s, _ := movableStore(t)
	m := FailoverMove{Workspace: "demo", Policy: "p", From: "one", To: "two", State: "asking", StartedAt: time.Now().UTC()}
	s.failoverMoves[m.Key()] = &m
	ended, err := s.EndFailoverFault("demo", "p")
	if ended || err == nil || !strings.Contains(err.Error(), "which this release does not know") {
		t.Errorf("ended = %v, err = %v, want a refusal naming the unknown state", ended, err)
	}
	if got := s.ListFailoverMoves(); len(got) != 1 || got[0].State != "asking" {
		t.Errorf("records = %+v, want the record as it was", got)
	}
}
