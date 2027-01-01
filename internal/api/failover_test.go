package api

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The failovers section (I-1076 FO3, design section 2): parsed, validated
// against the manifest's own teams and accounts, stored, and kept through a
// restart. Nothing acts on a stored policy.

const failoverBase = `workspace:
  name: demo
accounts:
- name: ultra-a
  harness: claude
  env:
    CLAUDE_CONFIG_DIR: /logins/ultra-a
- name: enterprise
  harness: claude
  metered: false
- name: ultra-b
  harness: claude
  env:
    CLAUDE_CONFIG_DIR: /logins/ultra-b
- name: codex-a
  harness: codex
- name: open-a
  harness: opencode
- name: open-b
  harness: opencode
  metered: false
teams:
- name: alpha
  roles:
  - name: supervisor
    replicas: 0
    runtime: {image: claude, command: sleep}
    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}
  - name: builder
    replicas: 0
    runtime: {image: claude, command: sleep}
    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}
- name: alpha-ent
  roles:
  - name: supervisor
    replicas: 0
    runtime: {image: claude, command: sleep}
    shift: {handoff: "/h/{session}.md", handoff_marker: DONE}
- name: beta
  roles:
  - name: worker
    replicas: 0
    runtime: {image: opencode, command: sleep}
`

const goodPolicy = `failovers:
- name: alpha-off-ultra
  scope: {team: alpha}
  accounts: [ultra-a, enterprise]
  action: relogin
`

// reloginUnless is a policy's extra keys, with action relogin when they name
// none: these tests are not about the default action.
func reloginUnless(extra string) string {
	if strings.Contains(extra, "action:") {
		return extra
	}
	return "  action: relogin\n" + extra
}

func parseFailovers(t *testing.T, failovers string) (*Manifest, error) {
	t.Helper()
	return ParseManifestBytes([]byte(failoverBase + failovers))
}

func mustFailovers(t *testing.T, failovers string) *Manifest {
	t.Helper()
	m, err := parseFailovers(t, failovers)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return m
}

func TestTheFailoversSectionParsesFromYAMLWithItsDefaults(t *testing.T) {
	t.Parallel()
	m := mustFailovers(t, goodPolicy)
	if len(m.Failovers) != 1 || m.Failovers[0].Name != "alpha-off-ultra" || m.Failovers[0].Scope.Team != "alpha" {
		t.Fatalf("failovers = %+v", m.Failovers)
	}
	if got := m.Failovers[0].Accounts; len(got) != 2 || got[0] != "ultra-a" || got[1] != "enterprise" {
		t.Errorf("accounts = %v, want the order written", got)
	}
}

func TestTheFailoversSectionParsesFromTOML(t *testing.T) {
	t.Parallel()
	m, err := ParseManifestBytes([]byte(`
[workspace]
name = "demo"

[[account]]
name = "ultra-a"
harness = "claude"

[[account]]
name = "enterprise"
harness = "claude"
metered = false

[[team]]
name = "alpha"
  [[team.role]]
  name = "supervisor"
  replicas = 0
    [team.role.runtime]
    image = "claude"
    command = "sleep"

[[failover]]
name = "alpha-off-ultra"
mode = "dry-run"
accounts = ["ultra-a", "enterprise"]
action = "relogin"
cooldown = "6h"
  [failover.scope]
  team = "alpha"
  [failover.trigger]
  at_or_above = 85
  [failover.failback]
  mode = "auto"
  when = "below"
  below = 40
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(m.Failovers) != 1 {
		t.Fatalf("failovers = %+v, want one", m.Failovers)
	}
	f := m.Failovers[0]
	if f.Scope.Team != "alpha" || f.Trigger.AtOrAbove != 85 || f.Failback.Mode != "auto" || f.Failback.Below != 40 || f.Cooldown != "6h" {
		t.Errorf("failover = %+v", f)
	}
}

// Each rule of design section 2 and section 9 refuses its bad case, and the
// error names the rule.
func TestTheFailoversSectionRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	pol := func(extra string) string {
		return "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n" + reloginUnless(extra)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"no name", "failovers:\n- scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n  action: relogin\n", "name"},
		{"name not addressable", "failovers:\n- name: Bad Name\n  scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n  action: relogin\n", "name"},
		{"duplicate name", goodPolicy + "- name: alpha-off-ultra\n  scope: {team: beta}\n  accounts: [open-a, enterprise]\n  action: relogin\n", "duplicate"},
		{"unknown mode", pol("  mode: sometimes\n"), "mode"},
		{"unknown action", pol("  action: teleport\n"), "action"},
		{"no scope team", "failovers:\n- name: p\n  accounts: [ultra-a, enterprise]\n  action: relogin\n", "scope.team"},
		{"scope team not in the manifest", "failovers:\n- name: p\n  scope: {team: nowhere}\n  accounts: [ultra-a, enterprise]\n  action: relogin\n", "nowhere"},
		{"scope role not in the team", "failovers:\n- name: p\n  scope: {team: alpha, roles: [ghost]}\n  accounts: [ultra-a, enterprise]\n  action: relogin\n", "ghost"},
		{"one account", "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a]\n  action: relogin\n", "accounts"},
		{"account listed twice", "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a, ultra-a]\n  action: relogin\n", "twice"},
		{"account not declared", "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a, nowhere-login]\n  action: relogin\n", "nowhere-login"},
		{"account of another harness", "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a, open-a]\n  action: relogin\n", "harness"},
		{"primary is unmetered", "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [enterprise, ultra-a]\n  action: relogin\n", "metered"},
		{"primary harness sends no reading", "failovers:\n- name: p\n  scope: {team: beta}\n  accounts: [open-a, open-b]\n  action: relogin\n", "reading"},
		{"hysteresis is zero", pol("  failback: {when: below, below: 95}\n"), "below"},
		{"below with no when below", pol("  failback: {when: reset, below: 40}\n"), "below"},
		{"when below with no below", pol("  failback: {when: below}\n"), "below"},
		{"unknown failback mode", pol("  failback: {mode: wish}\n"), "failback.mode"},
		{"unknown failback when", pol("  failback: {when: someday}\n"), "failback.when"},
		{"cooldown under an hour", pol("  cooldown: 30m\n"), "cooldown"},
		{"cooldown not a duration", pol("  cooldown: soon\n"), "cooldown"},
		{"fresh_within past the reading max age", pol("  trigger: {fresh_within: 20m}\n"), "fresh_within"},
		{"at_or_above is zero or negative", pol("  trigger: {at_or_above: -5}\n"), "at_or_above"},
		{"at_or_above past 100", pol("  trigger: {at_or_above: 140}\n"), "at_or_above"},
		{"unknown window", pol("  trigger: {window: fortnight}\n"), "window"},
		{"negative max moves", pol("  max_moves_per_window: -1\n"), "max_moves_per_window"},
		{"swap-team with no mirror", pol("  action: swap-team\n"), "mirror"},
		{"mirror is not a team", pol("  action: swap-team\n  mirror: nowhere\n"), "nowhere"},
		{"mirror is the scope team", pol("  action: swap-team\n  mirror: alpha\n"), "mirror"},
		{"relogin with a mirror", pol("  mirror: alpha-ent\n"), "mirror"},
		{"two policies on one team", goodPolicy + "- name: other\n  scope: {team: alpha}\n  accounts: [ultra-b, enterprise]\n  action: relogin\n", "overlap"},
		{"a role-narrowed policy over a whole-team one", goodPolicy + "- name: other\n  scope: {team: alpha, roles: [builder]}\n  accounts: [ultra-b, enterprise]\n  action: relogin\n", "overlap"},
	} {
		_, err := ParseManifestBytes([]byte(failoverBase + tc.body))
		if err == nil {
			t.Errorf("%s: parsed, want a refusal", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not name %q", tc.name, err, tc.want)
		}
	}
}

// Policies whose scopes do not meet are accepted side by side: two roles of
// one team, and two teams.
func TestPoliciesWithDisjointScopesAreAccepted(t *testing.T) {
	t.Parallel()
	body := `failovers:
- name: sup
  scope: {team: alpha, roles: [supervisor]}
  accounts: [ultra-a, enterprise]
  action: relogin
- name: bld
  scope: {team: alpha, roles: [builder]}
  accounts: [ultra-b, enterprise]
  action: relogin
- name: ent
  scope: {team: alpha-ent}
  accounts: [ultra-a, enterprise]
  action: relogin
`
	if _, err := parseFailovers(t, body); err != nil {
		t.Fatalf("disjoint scopes were refused: %v", err)
	}
}

func TestApplyStoresAPolicyWithItsDefaultsFilled(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got := s.ListFailovers()
	if len(got) != 1 {
		t.Fatalf("failovers = %+v, want one", got)
	}
	f := got[0]
	if f.Workspace != "demo" || f.Name != "alpha-off-ultra" || f.Team != "alpha" || f.Key() != "demo/alpha-off-ultra" {
		t.Errorf("identity = %+v", f)
	}
	if !f.Enabled || f.Mode != FailoverModeDryRun || f.Status() != "dry-run" {
		t.Errorf("a policy with no mode must be enabled in dry-run; got enabled=%v mode=%q status=%q", f.Enabled, f.Mode, f.Status())
	}
	if f.Action != FailoverActionRelogin || f.Window != "seven_day" || f.AtOrAbove != 90 ||
		f.ResetMoreThan != 12*time.Hour || f.FreshWithin != 15*time.Minute {
		t.Errorf("trigger defaults = %+v", f)
	}
	if f.FailbackMode != FailbackAlert || f.FailbackWhen != FailbackWhenReset || f.Cooldown != 12*time.Hour || f.MaxMovesPerWindow != 1 {
		t.Errorf("failback and cooldown defaults = %+v", f)
	}
	if len(f.Accounts) != 2 || f.Accounts[0] != "ultra-a" || f.CreatedAt.IsZero() {
		t.Errorf("accounts or time = %+v", f)
	}
}

func TestAPolicyShowsDisabledDryRunOrEnabled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ extra, want string }{
		{"  enabled: false\n", "disabled"},
		{"  enabled: false\n  mode: enabled\n", "disabled"},
		{"  mode: dry-run\n", "dry-run"},
		{"  mode: enabled\n", "enabled"},
	} {
		s := NewStore()
		body := "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n" + reloginUnless(tc.extra)
		if err := mustFailovers(t, body).Apply(s); err != nil {
			t.Fatalf("apply %q: %v", tc.extra, err)
		}
		if got := s.ListFailovers(); len(got) != 1 || got[0].Status() != tc.want {
			t.Errorf("%q: status = %+v, want %q", tc.extra, got, tc.want)
		}
	}
}

// A later apply of the same name updates it and keeps its creation time; an
// apply that omits it keeps it stored, as disabled, so it stays visible.
func TestApplyUpdatesAPolicyAndMarksOmittedOnesDisabled(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	stored := s.ListFailovers()
	if len(stored) != 1 {
		t.Fatalf("after the first apply = %+v, want one policy", stored)
	}
	first := stored[0].CreatedAt
	if err := mustFailovers(t, goodPolicy+"  cooldown: 6h\n").Apply(s); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	got := s.ListFailovers()
	if len(got) != 1 || got[0].Cooldown != 6*time.Hour || !got[0].CreatedAt.Equal(first) {
		t.Fatalf("after an update = %+v", got)
	}
	if err := mustFailovers(t, "").Apply(s); err != nil {
		t.Fatalf("apply with no failovers: %v", err)
	}
	got = s.ListFailovers()
	if len(got) != 1 {
		t.Fatalf("an apply that omitted the policy dropped it: %+v", got)
	}
	if got[0].Status() != "disabled" || got[0].Cooldown != 6*time.Hour || !got[0].CreatedAt.Equal(first) {
		t.Fatalf("an omitted policy = %+v, want it stored as disabled with its settings and creation time kept", got[0])
	}
}

// Control: a manifest with no failovers parses, applies and stores none.
func TestAManifestWithNoFailoversStoresNone(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := mustFailovers(t, "").Apply(s); err != nil {
		t.Fatal(err)
	}
	if got := s.ListFailovers(); len(got) != 0 {
		t.Fatalf("failovers = %+v, want none", got)
	}
}

func TestAListedPolicyIsASnapshot(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatal(err)
	}
	got := s.ListFailovers()
	if len(got) != 1 {
		t.Fatalf("failovers = %+v, want one", got)
	}
	got[0].Accounts[0] = "changed"
	if again := s.ListFailovers(); again[0].Accounts[0] != "ultra-a" {
		t.Fatalf("a change to a listed policy reached the store: %+v", again[0])
	}
}

func TestFailoversSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt: %v", err)
	}
	if err := mustFailovers(t, goodPolicy+"  cooldown: 6h\n  mode: enabled\n").Apply(s1); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := s1.CloseBolt(); err != nil {
		t.Fatalf("CloseBolt: %v", err)
	}
	s2 := NewStore()
	if err := s2.OpenBolt(path); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = s2.CloseBolt() })
	got := s2.ListFailovers()
	if len(got) != 1 || got[0].Name != "alpha-off-ultra" || got[0].Cooldown != 6*time.Hour || got[0].Mode != FailoverModeEnabled {
		t.Fatalf("failovers after a restart = %+v", got)
	}
}
