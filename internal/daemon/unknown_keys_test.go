package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

const unknownKeyManifest = "[workspace]\nname = \"ws\"\n[[team]]\nname = \"crew\"\n[[team.role]]\nname = \"worker\"\nreplicas = 0\nfrobnicate = true\n[team.role.runtime]\ncommand = \"/bin/sleep\"\n"

func TestApplyRefusesAnUnknownKeyWhenTheHostSaysRefuse(t *testing.T) {
	d := newHandlerDaemon(t)
	d.refuseUnknownKeys = true
	resp := d.handleApply(mustMarshal(t, daemonrpc.ApplyParams{ManifestData: []byte(unknownKeyManifest)}))
	if !strings.Contains(resp.Error, "frobnicate") {
		t.Errorf("apply error = %q, want a refusal naming the key", resp.Error)
	}
	for _, team := range d.store.ListTeams() {
		t.Errorf("team %s was stored", team.Key())
	}
}

func TestApplyReportsAnUnknownKeyByDefault(t *testing.T) {
	d := newHandlerDaemon(t)
	resp := d.handleApply(mustMarshal(t, daemonrpc.ApplyParams{ManifestData: []byte(unknownKeyManifest)}))
	if resp.Error != "" {
		t.Fatalf("apply error = %q, want report mode to accept the file", resp.Error)
	}
	if !strings.Contains(string(resp.Result), "frobnicate") {
		t.Errorf("apply result = %s, want the key named", resp.Result)
	}
}

func TestDescribeNamesARoleHeldForAnUnknownKey(t *testing.T) {
	got := scheduleRefusedConditions(api.Team{Roles: []api.Role{
		{Name: "new", Held: "unknown key", UnknownKeys: []string{"Library"}},
	}})
	if len(got) != 1 || got[0].Role != "new" || got[0].Type != "UnknownKeys" || !strings.Contains(got[0].Message, "Library") {
		t.Errorf("conditions = %+v, want one UnknownKeys condition naming the role and key", got)
	}
}
