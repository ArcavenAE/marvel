package daemon

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// unlistedHost has no library installed. After stall, a check does not answer.
type unlistedHost struct {
	mu    sync.Mutex
	block chan struct{}
}

func (h *unlistedHost) Roots() ([]string, error) { return nil, nil }
func (*unlistedHost) Tool(string) (string, bool) { return "", false }
func (*unlistedHost) Var(string) (string, bool)  { return "", false }
func (*unlistedHost) MarvelVersion() string      { return "dev" }
func (*unlistedHost) SpawnLog() (string, error)  { return "", nil }
func (h *unlistedHost) Accepted() ([]config.AcceptedLibrary, error) {
	h.mu.Lock()
	block := h.block
	h.mu.Unlock()
	if block != nil {
		<-block
	}
	return nil, nil
}

func (h *unlistedHost) stall(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	h.mu.Lock()
	defer h.mu.Unlock()
	h.block = block
}

func heldDaemon(t *testing.T) (*Daemon, *unlistedHost) {
	t.Helper()
	d := newHandlerDaemon(t)
	host := &unlistedHost{}
	d.sessMgr.Libraries = host
	if resp := applyManifest(t, d, `
[workspace]
name = "held"

[[team]]
name = "squad"

  [[team.role]]
  name = "builder"
  replicas = 1
    [team.role.runtime]
    image = "sleep"
    command = "sleep"
`); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	if err := d.store.UpdateTeam("held/squad", func(team *api.Team) error {
		team.Company = "acme-roles"
		team.Roles[0].Definition = "role/builder"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return d, host
}

// run asks for a one-off seat of the role until the check has answered.
func runHeld(t *testing.T, d *Daemon) daemonrpc.Response {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp := d.handleRun(mustMarshal(t, daemonrpc.RunParams{
			Workspace: "held", Team: "squad", Role: "builder",
			RuntimeCommand: "sleep", RuntimeArgs: []string{"300"},
		}))
		if !strings.Contains(resp.Error, "still being checked") || time.Now().After(deadline) {
			return resp
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// marvel run does not start a definition role that has no passed check.
func TestRunWithoutAPassIsRefused(t *testing.T) {
	d, host := heldDaemon(t)
	host.stall(t)
	resp := d.handleRun(mustMarshal(t, daemonrpc.RunParams{
		Workspace: "held", Team: "squad", Role: "builder",
		RuntimeCommand: "sleep", RuntimeArgs: []string{"300"},
	}))
	if !strings.Contains(resp.Error, "still being checked") {
		t.Fatalf("run with no pass: %q, want a refusal while checking", resp.Error)
	}
}

// reset-health releases a held role, and the refusal names that command.
func TestResetHealthReleasesAHeldRole(t *testing.T) {
	d, host := heldDaemon(t)
	first := runHeld(t, d)
	if !strings.Contains(first.Error, "is not installed in any root") {
		t.Fatalf("setup: run said %q", first.Error)
	}
	if !strings.Contains(first.Error, "marvel reset-health held/squad --role builder") {
		t.Errorf("the refusal does not name the command that releases it: %q", first.Error)
	}
	host.stall(t)
	if resp := d.handleResetHealth(mustMarshal(t, daemonrpc.ResetHealthParams{TeamKey: "held/squad", Role: "builder"})); resp.Error != "" {
		t.Fatalf("reset-health: %s", resp.Error)
	}
	if got := runHeld(t, d); strings.Contains(got.Error, "is not installed in any root") {
		t.Fatalf("after reset-health the role is still refused for the old reason: %q", got.Error)
	}
}

func resetBuilder(t *testing.T, d *Daemon) daemonrpc.Response {
	t.Helper()
	return d.handleResetHealth(mustMarshal(t, daemonrpc.ResetHealthParams{TeamKey: "held/squad", Role: "builder"}))
}

// A hold that was the only thing to release is not "nothing to clear".
func TestResetHealthSaysItReleasedAHold(t *testing.T) {
	d, _ := heldDaemon(t)
	runHeld(t, d)
	resp := resetBuilder(t, d)
	var res struct {
		Cleared bool `json:"cleared"`
	}
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		t.Fatalf("reset-health: %q: %v", resp.Error, err)
	}
	if !res.Cleared {
		t.Errorf("cleared = false after releasing a hold, want true")
	}
}

// A hold that could not be released is reported, and stays.
func TestResetHealthReportsAFailedRelease(t *testing.T) {
	d, _ := heldDaemon(t)
	runHeld(t, d)
	d.store.LibraryHoldDeleteFault = func() error { return errors.New("disk full") }
	if resp := resetBuilder(t, d); !strings.Contains(resp.Error, "disk full") {
		t.Errorf("reset-health with a failing delete answered %q %s, want the error", resp.Error, resp.Result)
	}
	if _, held := d.store.LibraryHold("held/squad/builder"); !held {
		t.Errorf("the hold is gone after a failed delete")
	}
}

// describe lists a hold even when the role wants no seat.
func TestDescribeListsAHeldRole(t *testing.T) {
	d, _ := heldDaemon(t)
	if err := d.store.PutLibraryHold(api.LibraryHold{
		Key: "held/squad/builder", Inputs: "x",
		Reason: "refused; held until `marvel reset-health held/squad --role builder`",
	}); err != nil {
		t.Fatal(err)
	}
	out, err := d.describeTeam("held/squad")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range out.Conditions {
		if c.Role == "builder" && strings.Contains(c.Message, "marvel reset-health held/squad --role builder") {
			return
		}
	}
	t.Errorf("describe shows no hold: %v", out.Conditions)
}
