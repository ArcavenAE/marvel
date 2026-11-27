package main

import (
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime"
)

// Each tape that uses the stand-in seat has a manifest in docs/media. These
// tests hold each manifest to the story its tape tells (aae-orc-90kp4).

// tapeManifestRoles parses docs/media/<name>.toml and returns the roles of its
// one team.
func tapeManifestRoles(t *testing.T, name string) []api.ManifestRole {
	t.Helper()
	m, err := api.ParseManifest(filepath.Join("..", "..", "docs", "media", name+".toml"))
	if err != nil {
		t.Fatalf("docs/media/%s.toml: %v; the %s tape needs a manifest that parses", name, err, name)
	}
	if len(m.Teams) != 1 || len(m.Teams[0].Roles) == 0 {
		t.Fatalf("docs/media/%s.toml: want one team with at least one role", name)
	}
	return m.Teams[0].Roles
}

// flagValue is the argument after flag, or "".
func flagValue(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func TestTapeManifestsRunTheStandInSeat(t *testing.T) {
	adapters := runtime.NewRegistry()
	for _, name := range []string{"m1", "e2", "m2"} {
		t.Run(name, func(t *testing.T) {
			for _, r := range tapeManifestRoles(t, name) {
				if r.Runtime.Command != "tape-seat.sh" {
					t.Errorf("role %s runs %q, want the stand-in seat tape-seat.sh", r.Name, r.Runtime.Command)
				}
				if got := adapters.Resolve(r.Runtime.Image).Name(); got != "generic" {
					t.Errorf("role %s image %q launches through the %s adapter, want generic so no harness flags or login are involved", r.Name, r.Runtime.Image, got)
				}
				if r.HealthCheck == nil || r.HealthCheck.Type != "heartbeat" {
					t.Errorf("role %s has no heartbeat healthcheck, so HEALTH does not show the seat reporting", r.Name)
				}
			}
		})
	}
}

func TestM1ManifestAsksForAHandoffOnContextPressure(t *testing.T) {
	roles := tapeManifestRoles(t, "m1")
	if len(roles) != 1 || roles[0].Replicas != 1 {
		t.Fatalf("m1 wants one role with one replica, so one seat hands off to one successor; got %d role(s)", len(roles))
	}
	r := roles[0]
	s := r.Shift
	if s == nil {
		t.Fatal("m1 declares no shift, so marvel never asks for a handoff")
	}
	if s.On != api.ShiftTriggerContextPressure || len(s.Any) != 0 {
		t.Errorf("m1 shifts on %q with %d listed conditions, want context-pressure only: max_age cannot fire inside a tape", s.On, len(s.Any))
	}
	if s.HeadroomTokens <= 0 || s.HeadroomTokens >= r.Runtime.ContextWindow {
		t.Errorf("m1 headroom %d against window %d, want above 0 and below the window", s.HeadroomTokens, r.Runtime.ContextWindow)
	}
	if s.Handoff != "~/handoffs/{session}.md" {
		t.Errorf("m1 handoff path %q, want ~/handoffs/{session}.md, so the tape can print it with no host path typed", s.Handoff)
	}
	if s.HandoffMarker == "" || s.HandoffWindow == "" {
		t.Errorf("m1 wants a handoff marker and window; got %q and %q", s.HandoffMarker, s.HandoffWindow)
	}
	if got := flagValue(r.Runtime.Args, "--profile"); got != "climb" {
		t.Errorf("m1's seat runs profile %q, want climb, so its context fills", got)
	}
	if got, want := flagValue(r.Runtime.Args, "--window"), r.Runtime.ContextWindow; got != strconv.Itoa(want) {
		t.Errorf("m1's seat reports against window %q and the role declares %d; they must match", got, want)
	}
}

func TestE2ManifestReplacesACrashedSeat(t *testing.T) {
	roles := tapeManifestRoles(t, "e2")
	if len(roles) != 1 || roles[0].Replicas < 2 {
		t.Fatalf("e2 wants one role with at least two replicas, so one seat stays up while the other is replaced")
	}
	r := roles[0]
	if r.RestartPolicy != string(api.RestartAlways) {
		t.Errorf("e2 restart_policy %q, want always", r.RestartPolicy)
	}
	if r.Shift != nil {
		t.Error("e2 declares a shift; the only replacement on this tape is the crash")
	}
}

func TestM2ManifestShowsTwoAccounts(t *testing.T) {
	roles := tapeManifestRoles(t, "m2")
	if len(roles) < 2 {
		t.Fatalf("m2 wants two roles on two accounts; got %d", len(roles))
	}
	keys, labels, fiveHour := map[api.AccountKey]bool{}, map[string]bool{}, map[string]bool{}
	for _, r := range roles {
		keys[api.AccountKeyOf(api.Session{Runtime: api.Runtime{Name: r.Runtime.Image}})] = true
		if r.Runtime.AccountLabel == "" {
			t.Errorf("m2 role %s declares no account_label, so ACCOUNT shows a hash", r.Name)
		}
		labels[r.Runtime.AccountLabel] = true
		fiveHour[flagValue(r.Runtime.Args, "--five-hour")] = true
	}
	if len(keys) != len(roles) || len(labels) != len(roles) {
		t.Errorf("m2's %d roles make %d account keys and %d labels, want one of each per role", len(roles), len(keys), len(labels))
	}
	if len(fiveHour) != len(roles) || fiveHour[""] {
		t.Errorf("m2's roles need different --five-hour figures, so the two accounts read differently; got %v", fiveHour)
	}
}
