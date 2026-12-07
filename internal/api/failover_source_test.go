package api

import (
	"strings"
	"testing"
)

// An apply disables only the policies its own manifest source declared before
// and now omits (I-1076 FO3 fix F1, director ruling 01M99DK5ZC, 2026-12-07):
// two manifests of one workspace do not disable each other's policies, and a
// policy name two sources both declare is refused.

const (
	sourceA = "kinu:/etc/marvel/a.yaml"
	sourceB = "kinu:/etc/marvel/b.yaml"

	policyA = "failovers:\n- name: alpha-off-ultra\n  scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n"
	policyB = "failovers:\n- name: second\n  scope: {team: alpha-ent}\n  accounts: [ultra-b, enterprise]\n"
)

func applySrc(t *testing.T, s *Store, source, failovers string) error {
	t.Helper()
	return mustFailovers(t, failovers).ApplyFrom(s, source)
}

func policyStatuses(s *Store) map[string]string {
	out := map[string]string{}
	for _, f := range s.ListFailovers() {
		out[f.Name] = f.Status()
	}
	return out
}

func TestAPolicyRecordsTheSourceThatDeclaredIt(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	if got := s.ListFailovers(); len(got) != 1 || got[0].Source != sourceA {
		t.Fatalf("policies = %+v, want one from %s", got, sourceA)
	}
}

func TestApplyingOneManifestLeavesASiblingsPoliciesLive(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	if err := applySrc(t, s, sourceB, policyB); err != nil {
		t.Fatal(err)
	}
	if got := policyStatuses(s); got["alpha-off-ultra"] != "dry-run" || got["second"] != "dry-run" {
		t.Fatalf("after both applies = %v, want both live", got)
	}
	// B again, unchanged: A's policy stays live.
	if err := applySrc(t, s, sourceB, policyB); err != nil {
		t.Fatal(err)
	}
	if got := policyStatuses(s); got["alpha-off-ultra"] != "dry-run" {
		t.Errorf("a re-apply of B disabled A's policy: %v", got)
	}
	// B drops its own policy: only B's goes disabled.
	if err := applySrc(t, s, sourceB, ""); err != nil {
		t.Fatal(err)
	}
	if got := policyStatuses(s); got["alpha-off-ultra"] != "dry-run" || got["second"] != "disabled" {
		t.Errorf("after B omits its policy = %v, want A's live and B's disabled", got)
	}
}

func TestASourceThatOmitsItsOwnPolicyDisablesIt(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	if err := applySrc(t, s, sourceA, ""); err != nil {
		t.Fatal(err)
	}
	if got := policyStatuses(s); got["alpha-off-ultra"] != "disabled" {
		t.Errorf("statuses = %v, want the omitted policy disabled", got)
	}
	// Naming it again from the same source enables it.
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	if got := policyStatuses(s); got["alpha-off-ultra"] != "dry-run" {
		t.Errorf("statuses = %v, want it live again", got)
	}
}

func TestAPolicyNameTwoSourcesDeclareIsRefused(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	// B declares the same name, over a scope of its own.
	clash := "failovers:\n- name: alpha-off-ultra\n  scope: {team: alpha-ent}\n  accounts: [ultra-b, enterprise]\n"
	err := applySrc(t, s, sourceB, clash)
	if err == nil {
		t.Fatal("a name declared by two sources was accepted")
	}
	if !strings.Contains(err.Error(), "alpha-off-ultra") || !strings.Contains(err.Error(), sourceA) {
		t.Errorf("error = %q, want it to name the policy and the source that holds it", err)
	}
	got := s.ListFailovers()
	if len(got) != 1 || got[0].Source != sourceA || got[0].Team != "alpha" {
		t.Errorf("stored policy after the refusal = %+v, want A's untouched", got)
	}
}

func TestARefusedApplyWritesNothingElse(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	both := policyB + "- name: alpha-off-ultra\n  scope: {team: alpha, roles: [builder]}\n  accounts: [ultra-b, enterprise]\n"
	_ = applySrc(t, s, sourceB, both)
	if got := policyStatuses(s); len(got) != 1 {
		t.Errorf("policies after a refused apply = %v, want only A's", got)
	}
}

func TestAnOmittedPolicyCanBeTakenByAnotherSource(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	if err := applySrc(t, s, sourceA, ""); err != nil {
		t.Fatal(err)
	}
	// The manifest moved to another path: the name is free once A omits it.
	if err := applySrc(t, s, sourceB, policyA); err != nil {
		t.Fatalf("a policy A no longer declares was refused to B: %v", err)
	}
	got := s.ListFailovers()
	if len(got) != 1 || got[0].Source != sourceB || got[0].Status() != "dry-run" {
		t.Errorf("policies = %+v, want one, live, from %s", got, sourceB)
	}
}

// An apply that carries no source cannot be told from any other, so it never
// conflicts and it sweeps only the policies that carry no source either.
func TestAnApplyWithNoSourceNeitherConflictsNorSweepsASourcesPolicies(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	if err := applySrc(t, s, "", policyB); err != nil {
		t.Fatalf("an apply with no source was refused: %v", err)
	}
	if got := policyStatuses(s); got["alpha-off-ultra"] != "dry-run" || got["second"] != "dry-run" {
		t.Errorf("statuses = %v, want both live", got)
	}
	if err := applySrc(t, s, "", policyA); err != nil {
		t.Fatalf("an apply with no source naming A's policy was refused: %v", err)
	}
}

// A policy of one source whose scope meets a stored enabled policy of another
// source is refused, as design section 2 says apply refuses a second policy
// over the same scope. Director ruling 01M99DQVHE (2026-12-07), reading 4.
func TestAPolicyOverAnotherSourcesScopeIsRefused(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil { // team alpha, every role
		t.Fatal(err)
	}
	narrower := "failovers:\n- name: other\n  scope: {team: alpha, roles: [builder]}\n  accounts: [ultra-b, enterprise]\n"
	err := applySrc(t, s, sourceB, narrower)
	if err == nil {
		t.Fatal("a policy over a scope another source's enabled policy holds was accepted")
	}
	if !strings.Contains(err.Error(), "other") || !strings.Contains(err.Error(), "alpha-off-ultra") {
		t.Errorf("error = %q, want it to name both policies", err)
	}
	if got := policyStatuses(s); len(got) != 1 || got["alpha-off-ultra"] != "dry-run" {
		t.Errorf("policies after the refusal = %v, want only A's, live", got)
	}
}

func TestAPolicyOverADisabledPolicysScopeIsAccepted(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	if err := applySrc(t, s, sourceA, ""); err != nil { // A omits it: disabled, holds no scope
		t.Fatal(err)
	}
	narrower := "failovers:\n- name: other\n  scope: {team: alpha, roles: [builder]}\n  accounts: [ultra-b, enterprise]\n"
	if err := applySrc(t, s, sourceB, narrower); err != nil {
		t.Fatalf("a policy over a disabled policy's scope was refused: %v", err)
	}
	if got := policyStatuses(s); got["other"] != "dry-run" || got["alpha-off-ultra"] != "disabled" {
		t.Errorf("statuses = %v", got)
	}
}

// The source's own earlier policy, which this apply omits and so disables,
// holds no scope against the apply that omits it.
func TestASourceMayRedeclareItsOwnScopeUnderANewName(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := applySrc(t, s, sourceA, policyA); err != nil {
		t.Fatal(err)
	}
	renamed := "failovers:\n- name: renamed\n  scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n"
	if err := applySrc(t, s, sourceA, renamed); err != nil {
		t.Fatalf("a source was refused its own scope under a new name: %v", err)
	}
	if got := policyStatuses(s); got["renamed"] != "dry-run" || got["alpha-off-ultra"] != "disabled" {
		t.Errorf("statuses = %v", got)
	}
}

// A refused apply writes nothing: not the policy that was refused, not a
// sibling it named, and not the sweep that would have disabled the source's
// own omitted policy.
func TestARefusedApplyDoesNotSweepTheSourcesOwnPolicies(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]string{
		"a name another source declares": "failovers:\n- name: alpha-off-ultra\n  scope: {team: alpha, roles: [builder]}\n  accounts: [ultra-b, enterprise]\n",
		"a scope another source holds":   "failovers:\n- name: other\n  scope: {team: alpha, roles: [builder]}\n  accounts: [ultra-b, enterprise]\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := NewStore()
			if err := applySrc(t, s, sourceA, policyA); err != nil {
				t.Fatal(err)
			}
			if err := applySrc(t, s, sourceB, policyB); err != nil {
				t.Fatal(err)
			}
			// B now omits "second" and adds one policy that is refused.
			if err := applySrc(t, s, sourceB, refused); err == nil {
				t.Fatal("the apply was accepted")
			}
			got := policyStatuses(s)
			if len(got) != 2 || got["alpha-off-ultra"] != "dry-run" || got["second"] != "dry-run" {
				t.Errorf("after the refusal = %v, want A's and B's earlier policies untouched and live", got)
			}
			for _, f := range s.ListFailovers() {
				if f.Name == "second" && f.Source != sourceB {
					t.Errorf("second now carries source %q", f.Source)
				}
			}
		})
	}
}
