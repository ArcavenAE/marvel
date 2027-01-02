package session

import (
	"encoding/json"
	"testing"

	"github.com/arcavenae/marvel/internal/runtime/claudecode"
)

// A call to a tool that does not exist carries whatever a model wrote as its
// name.
func TestAToolNameAModelWroteIsNotKept(t *testing.T) {
	line, err := json.Marshal(map[string]any{
		"type": "result", "subtype": "success", "is_error": true, "session_id": "run-1",
		"permission_denials": []map[string]string{{"tool_name": "SECRET tool; x", "tool_use_id": "c1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	events := parsed(t, claudecode.NewParser(claudecode.Config{}), string(line)+"\n")
	b := reaped(t, finishedRun{harness: "claude", events: events, scheduled: true})
	if c := b.streamCause(); c.Tool != "" || c.CallID != "c1" {
		t.Fatalf("cause = %+v, want the call with its name dropped", c)
	}
	if got := b.seat().Blocked.Refusals; len(got) != 1 || got[0].Tool != "" {
		t.Fatalf("refusals = %+v, want one with its name dropped", got)
	}
}
