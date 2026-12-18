package api

import (
	"strings"
	"testing"
	"time"
)

// docs/design/host-health-guard.md section 4.4 item 1: apply says which
// interactive roles declare no max-age shift trigger, as an advisory and never a
// refusal. A role with more than one replica may declare max-age (marvel#452),
// so it is reported like any other; a parked role is not.

func maxAgeRole(replicas int, mode RuntimeMode, shift *ManifestShift) ManifestRole {
	return ManifestRole{
		Name:     "sup",
		Replicas: replicas,
		Runtime:  ManifestRuntime{Image: "claude", Command: "claude", Mode: mode},
		Shift:    shift,
	}
}

func TestMaxAgeAdvisories(t *testing.T) {
	t.Parallel()
	const line = `team crew role sup: interactive role declares no max-age shift trigger, so a seat of it runs until something else ends it; advisory only`
	tests := []struct {
		name  string
		roles []ManifestRole
		want  []string
	}{
		{
			name:  "interactive, one replica, no shift block is reported",
			roles: []ManifestRole{maxAgeRole(1, RuntimeModeInteractive, nil)},
			want:  []string{line},
		},
		{
			name:  "a shift block with another trigger is reported",
			roles: []ManifestRole{maxAgeRole(1, RuntimeModeInteractive, &ManifestShift{On: ShiftTriggerContextPressure, HeadroomTokens: 1000})},
			want:  []string{line},
		},
		{
			name:  "a shift block with no trigger is reported",
			roles: []ManifestRole{maxAgeRole(1, RuntimeModeInteractive, &ManifestShift{Handoff: "/h/{session}.md"})},
			want:  []string{line},
		},
		{
			name:  "the single form max-age says nothing",
			roles: []ManifestRole{maxAgeRole(1, RuntimeModeInteractive, &ManifestShift{On: ShiftTriggerMaxAge, MaxAge: "72h"})},
		},
		{
			name: "max-age inside the list form says nothing",
			roles: []ManifestRole{maxAgeRole(1, RuntimeModeInteractive, &ManifestShift{Any: []ManifestShiftCondition{
				{On: ShiftTriggerContextPressure, HeadroomTokens: 1000},
				{On: ShiftTriggerMaxAge, MaxAge: "72h"},
			}})},
		},
		{
			name:  "a headless role is never reported",
			roles: []ManifestRole{maxAgeRole(1, RuntimeModeHeadless, nil)},
		},
		{
			name:  "two replicas are reported",
			roles: []ManifestRole{maxAgeRole(2, RuntimeModeInteractive, nil)},
			want:  []string{line},
		},
		{
			name:  "a parked role is not reported",
			roles: []ManifestRole{maxAgeRole(0, RuntimeModeInteractive, nil)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := &Manifest{Teams: []ManifestTeam{{Name: "crew", Roles: tt.roles}}}
			got := m.MaxAgeAdvisories()
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("advisories =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

// The warning describes the max-age replacement only: a context-pressure
// replacement may stand beside one other (per-seat-replace.md, D7), so "one
// replacement at a time" is not true of the role.
func TestMaxAgeBacklogAdvisoryScopesTheOneAtATimeClaimToMaxAge(t *testing.T) {
	t.Parallel()
	role := maxAgeRole(2, RuntimeModeInteractive, &ManifestShift{On: ShiftTriggerMaxAge, MaxAge: "8h"})
	m := &Manifest{Teams: []ManifestTeam{{Name: "crew", Roles: []ManifestRole{role}}}}
	got := m.MaxAgeBacklogAdvisories(func(string, string) []time.Duration { return []time.Duration{9 * time.Hour} })
	if len(got) != 1 {
		t.Fatalf("advisories %v, want one", got)
	}
	if !strings.Contains(got[0], "one max-age replacement at a time") {
		t.Errorf("advisory %q does not scope the one-at-a-time claim to max-age", got[0])
	}
	if strings.Contains(strings.ReplaceAll(got[0], "one max-age replacement at a time", ""), "one replacement at a time") {
		t.Errorf("advisory %q still says one replacement at a time for the whole role", got[0])
	}
}

// Desk mldvam-2: apply warns, naming the role and how many seats are already
// past the max-age, because the first ticks after it ask each of them.
func TestMaxAgeBacklogAdvisories(t *testing.T) {
	t.Parallel()
	maxAge := func(v string) *ManifestShift { return &ManifestShift{On: ShiftTriggerMaxAge, MaxAge: v} }
	ages := func(by map[string][]time.Duration) func(team, role string) []time.Duration {
		return func(team, role string) []time.Duration { return by[team+"/"+role] }
	}
	tests := []struct {
		name  string
		role  ManifestRole
		ages  []time.Duration
		want  string
		quiet bool
	}{
		{
			name: "two seats past the age", role: maxAgeRole(2, RuntimeModeInteractive, maxAge("8h")), ages: []time.Duration{9 * time.Hour, 100 * time.Hour},
			want: "team crew role sup: 2 seats are already past the 8h0m0s max-age",
		},
		{
			name: "one seat past and one under", role: maxAgeRole(2, RuntimeModeInteractive, maxAge("8h")), ages: []time.Duration{9 * time.Hour, time.Hour},
			want: "team crew role sup: 1 seat is already past the 8h0m0s max-age",
		},
		{
			name: "a seat at exactly the age counts", role: maxAgeRole(1, RuntimeModeInteractive, maxAge("8h")), ages: []time.Duration{8 * time.Hour},
			want: "1 seat is already past",
		},
		{name: "no seat past the age says nothing", role: maxAgeRole(2, RuntimeModeInteractive, maxAge("8h")), ages: []time.Duration{time.Hour, 2 * time.Hour}, quiet: true},
		{name: "no seat running says nothing", role: maxAgeRole(2, RuntimeModeInteractive, maxAge("8h")), quiet: true},
		{
			name: "a role without max-age says nothing", role: maxAgeRole(2, RuntimeModeInteractive, &ManifestShift{On: ShiftTriggerContextPressure, HeadroomTokens: 1000}),
			ages: []time.Duration{100 * time.Hour}, quiet: true,
		},
		{
			name: "the smaller of two max-age bounds applies", role: maxAgeRole(1, RuntimeModeInteractive, &ManifestShift{Any: []ManifestShiftCondition{
				{On: ShiftTriggerMaxAge, MaxAge: "72h"}, {On: ShiftTriggerMaxAge, MaxAge: "8h"},
			}}), ages: []time.Duration{9 * time.Hour},
			want: "1 seat is already past the 8h0m0s max-age",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := &Manifest{Teams: []ManifestTeam{{Name: "crew", Roles: []ManifestRole{tt.role}}}}
			got := m.MaxAgeBacklogAdvisories(ages(map[string][]time.Duration{"crew/sup": tt.ages}))
			if tt.quiet {
				if len(got) != 0 {
					t.Fatalf("advisories = %q, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tt.want) {
				t.Fatalf("advisories = %q, want one containing %q", got, tt.want)
			}
		})
	}
}
