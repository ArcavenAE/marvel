package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

func TestApplyRefusesAKeyThatIsNotTextWhenTheHostSaysRefuse(t *testing.T) {
	d := newHandlerDaemon(t)
	d.refuseUnknownKeys = true
	manifest := "workspace: {name: ws}\nteams:\n  - name: crew\n    roles:\n      - name: worker\n        replicas: 0\n        7: x\n        runtime: {command: /bin/sleep}\n"
	resp := d.handleApply(mustMarshal(t, daemonrpc.ApplyParams{ManifestData: []byte(manifest)}))
	if !strings.Contains(resp.Error, "crew/worker: 7") {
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

// teamWithUnknownKey stores a team as a newer release would have written it.
func teamWithUnknownKey(t *testing.T, d *Daemon) {
	t.Helper()
	if err := d.store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatal(err)
	}
	var tm api.Team
	row := `{"Name":"crew","Workspace":"ws","TeamLibrary":"c","Roles":[{"Name":"worker","Library":"l","Replicas":0}]}`
	if err := json.Unmarshal([]byte(row), &tm); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateTeam(&tm); err != nil {
		t.Fatal(err)
	}
}

// marvel doctor reads teams over this RPC, so the names have to arrive.
func TestGetTeamsCarriesUnknownKeys(t *testing.T) {
	d := newHandlerDaemon(t)
	teamWithUnknownKey(t, d)
	resp := d.handleGet(mustMarshal(t, daemonrpc.GetParams{ResourceType: "teams"}))
	var teams []api.Team
	if err := json.Unmarshal(resp.Result, &teams); err != nil || len(teams) != 1 {
		t.Fatalf("get teams = %s %s", resp.Result, resp.Error)
	}
	if !slices.Contains(teams[0].UnknownKeys, "TeamLibrary") || !slices.Contains(teams[0].Roles[0].UnknownKeys, "Library") || teams[0].Roles[0].Held == "" {
		t.Errorf("team = %v, role = %v held %q, want both keys and the hold", teams[0].UnknownKeys, teams[0].Roles[0].UnknownKeys, teams[0].Roles[0].Held)
	}
}

func TestApplyPrintsTheTeamKeysItRemoved(t *testing.T) {
	d := newHandlerDaemon(t)
	teamWithUnknownKey(t, d)
	manifest := strings.Replace(unknownKeyManifest, "frobnicate = true\n", "", 1)
	resp := d.handleApply(mustMarshal(t, daemonrpc.ApplyParams{ManifestData: []byte(manifest)}))
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	if !strings.Contains(string(resp.Result), "TeamLibrary") {
		t.Errorf("apply result = %s, want the removed team key named", resp.Result)
	}
}

func TestTheHostSettingReachesApply(t *testing.T) {
	const sock = "/tmp/m-unknown.sock"
	for value, want := range map[string]bool{"report": false, "refuse": true} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		if err := os.MkdirAll(filepath.Join(home, ".marvel"), 0o700); err != nil {
			t.Fatal(err)
		}
		yaml := "clusters:\n  - name: mine\n    socket: " + sock + "\n    team_file_unknown_keys: " + value + "\n"
		if err := os.WriteFile(filepath.Join(home, ".marvel", "config.yaml"), []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		d := &Daemon{refuseUnknownKeys: !want}
		d.loadUnknownKeys(sock)
		if d.refuseUnknownKeys != want {
			t.Errorf("%s: refuse = %v, want %v", value, d.refuseUnknownKeys, want)
		}
	}
}
