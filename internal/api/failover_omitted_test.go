package api

import (
	"strings"
	"testing"
)

// A policy that the latest apply of its workspace omits is disabled, not
// dropped and not left live (I-1076 FO3, director ruling 2026-12-04): the
// manifest is the declaration, so a policy it no longer names must stop being
// able to act, and it stays in `get failovers` so the change is visible. A
// disabled policy holds no scope.

const otherWorkspaceBase = `workspace:
  name: other
accounts:
- name: ultra-a
  harness: claude
  env:
    CLAUDE_CONFIG_DIR: /logins/ultra-a
- name: enterprise
  harness: claude
  metered: false
teams:
- name: alpha
  roles:
  - name: supervisor
    replicas: 0
    runtime: {image: claude, command: sleep}
    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}
`

const otherPolicy = `failovers:
- name: other-policy
  scope: {team: alpha}
  accounts: [ultra-a, enterprise]
  action: relogin
`

func TestAnOmittedPolicyIsStoredAsDisabledAndStaysListed(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := mustFailovers(t, goodPolicy+"  mode: enabled\n").Apply(s); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if got := s.ListFailovers(); len(got) != 1 || got[0].Status() != "enabled" {
		t.Fatalf("before the omitting apply = %+v, want one enabled policy", got)
	}
	if err := mustFailovers(t, "").Apply(s); err != nil {
		t.Fatalf("omitting apply: %v", err)
	}
	got := s.ListFailovers()
	if len(got) != 1 || got[0].Name != "alpha-off-ultra" {
		t.Fatalf("after the omitting apply = %+v, want the policy still listed", got)
	}
	if got[0].Enabled || got[0].Status() != "disabled" {
		t.Errorf("omitted policy = enabled %v status %q, want disabled", got[0].Enabled, got[0].Status())
	}
}

func TestADisabledPolicyHoldsNoScopeSoAnOverlappingOneApplies(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	// The next manifest names a different policy over the same team. Applying
	// it omits the first, which becomes disabled, so no overlap remains.
	other := "failovers:\n- name: other\n  scope: {team: alpha, roles: [builder]}\n  accounts: [ultra-b, enterprise]\n  action: relogin\n"
	if err := mustFailovers(t, other).Apply(s); err != nil {
		t.Fatalf("an overlapping policy over an omitted one was refused: %v", err)
	}
	byName := map[string]string{}
	for _, f := range s.ListFailovers() {
		byName[f.Name] = f.Status()
	}
	if byName["alpha-off-ultra"] != "disabled" || byName["other"] != "dry-run" {
		t.Errorf("statuses = %v, want alpha-off-ultra disabled and other dry-run", byName)
	}
}

func TestAPolicyNamedAgainIsEnabledAgain(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if err := mustFailovers(t, "").Apply(s); err != nil {
		t.Fatalf("omitting apply: %v", err)
	}
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatalf("apply naming it again: %v", err)
	}
	if got := s.ListFailovers(); len(got) != 1 || got[0].Status() != "dry-run" {
		t.Fatalf("after naming it again = %+v, want the policy back at dry-run", got)
	}
}

// An enabled policy of another workspace is not touched by an apply of this
// one.
func TestAnApplyLeavesThePoliciesOfOtherWorkspacesAlone(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if m, err := ParseManifestBytes([]byte(otherWorkspaceBase + otherPolicy + "  mode: enabled\n")); err != nil {
		t.Fatalf("parse other: %v", err)
	} else if err := m.Apply(s); err != nil {
		t.Fatalf("apply other: %v", err)
	}
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatalf("apply demo: %v", err)
	}
	if err := mustFailovers(t, "").Apply(s); err != nil {
		t.Fatalf("omitting apply of demo: %v", err)
	}
	status := map[string]string{}
	for _, f := range s.ListFailovers() {
		status[f.Key()] = f.Status()
	}
	if status["demo/alpha-off-ultra"] != "disabled" {
		t.Errorf("demo policy = %q, want disabled (statuses %v)", status["demo/alpha-off-ultra"], status)
	}
	if status["other/other-policy"] != "enabled" {
		t.Errorf("a policy of another workspace = %q, want it untouched at enabled (statuses %v)", status["other/other-policy"], status)
	}
}

// Control: an apply that names a policy leaves another policy of its own
// workspace that it also names alone.
func TestAnApplyThatNamesAPolicyDoesNotDisableIt(t *testing.T) {
	t.Parallel()
	s := NewStore()
	body := goodPolicy + "- name: second\n  scope: {team: alpha-ent}\n  accounts: [ultra-b, enterprise]\n  action: relogin\n"
	if err := mustFailovers(t, body).Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	for _, f := range s.ListFailovers() {
		if !f.Enabled || strings.Contains(f.Status(), "disabled") {
			t.Errorf("policy %s = %q after an apply that named it, want it live", f.Name, f.Status())
		}
	}
}
