package session

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// A team stored before apply refused these keys still spawns. The copy its
// session record gets leaves the key out, and the role's own map is untouched.
func TestCreateDropsALiteralBearerFromTheStoredRecord(t *testing.T) {
	const sentinel = "SENTINEL-not-a-real-token"
	store := api.NewStore()
	mgr := NewManager(store, fake.New())
	if err := store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatal(err)
	}
	roleEnv := map[string]string{"ANTHROPIC_API_KEY": sentinel, "EDITOR": "vi", "EMPTY_SETTING": "", "OPENAI_API_KEY": ""}
	sess := &api.Session{
		Name: "agent-0", Workspace: "ws", Team: "agents", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}, Env: roleEnv},
	}
	logs := captureLog(t)

	if err := mgr.Create(sess); err != nil {
		t.Fatalf("create: %v, want the seat to start", err)
	}
	got, err := store.GetSession("ws/agent-0")
	if err != nil {
		t.Fatal(err)
	}
	if _, held := got.Runtime.Env["ANTHROPIC_API_KEY"]; held {
		t.Error("the stored session record holds the refused key")
	}
	if _, held := got.Runtime.Env["OPENAI_API_KEY"]; held {
		t.Error("the stored session record holds an empty refused key")
	}
	if v, ok := got.Runtime.Env["EMPTY_SETTING"]; !ok || v != "" || got.Runtime.Env["EDITOR"] != "vi" {
		t.Errorf("the other env did not survive: keys kept = %d", len(got.Runtime.Env))
	}
	if roleEnv["ANTHROPIC_API_KEY"] != sentinel {
		t.Error("the role's own env map was changed")
	}
	if !strings.Contains(logs.String(), "ANTHROPIC_API_KEY") {
		t.Error("the dropped key was not logged by name")
	}
	if strings.Contains(logs.String(), sentinel) {
		t.Error("the value reached the log")
	}
}

// A role with a backend overlay is refused for a literal credential today, by
// the overlay builder. It stays refused, so dropping the key cannot start a
// seat that was not starting. This pins behavior and passes without the change.
func TestCreateStillRefusesALiteralBearerOnABackendRole(t *testing.T) {
	const sentinel = "SENTINEL-not-a-real-token"
	store := api.NewStore()
	mgr := NewManager(store, fake.New())
	mgr.BackendOverlayDir = t.TempDir()
	if err := store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatal(err)
	}
	sess := &api.Session{
		Name: "agent-0", Workspace: "ws", Team: "agents", Role: "worker",
		Runtime: api.Runtime{Name: "claude", Command: "claude", Backend: string(api.BackendBedrock), Env: map[string]string{"ANTHROPIC_API_KEY": sentinel}},
	}
	logs := captureLog(t)

	err := mgr.Create(sess)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY carries a literal credential") {
		t.Fatalf("create = %v, want the overlay refusal naming the key", err)
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(logs.String(), sentinel) {
		t.Error("the value reached the error or the log")
	}
	for _, s := range store.ListSessions() {
		t.Errorf("session %s was recorded", s.Key())
	}
}
