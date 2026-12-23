package api

import (
	"strings"
	"testing"
)

// A policy that names no action moves by swap-team (operator ruling fo1204-1).
func TestAPolicyWithNoActionMovesBySwapTeam(t *testing.T) {
	t.Parallel()
	s := NewStore()
	body := "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n  mirror: alpha-ent\n"
	m, err := parseFailovers(t, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got := s.ListFailovers()
	if len(got) != 1 || got[0].Action != FailoverActionSwapTeam || got[0].Mirror != "alpha-ent" {
		t.Errorf("failovers = %+v, want one swap-team policy with mirror alpha-ent", got)
	}
}

// With no mirror there is no second team to move to. The policy is refused, and
// the message says the action was not written: it never falls back to relogin.
func TestAPolicyWithNoActionAndNoMirrorIsRefused(t *testing.T) {
	t.Parallel()
	_, err := parseFailovers(t, "failovers:\n- name: p\n  scope: {team: alpha}\n  accounts: [ultra-a, enterprise]\n")
	if err == nil {
		t.Fatal("parsed, want a refusal")
	}
	for _, want := range []string{"mirror", "swap-team", "action is not set"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}
