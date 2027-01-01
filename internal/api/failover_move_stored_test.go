package api

import (
	"strings"
	"testing"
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
