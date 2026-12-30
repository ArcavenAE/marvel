package team

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

const (
	secretArgSentinel = "SENTINEL-not-a-real-token"
	secretArgKey      = "mcp_servers.x.bearer_token"
	secretArgWS       = "test-codex-secret-args"
)

// secretArgRig is a team whose codex role runs a stub that only sleeps. A
// record written before apply refused secret args is modeled by writing the
// arg straight into the store.
type secretArgRig struct {
	t       *testing.T
	store   *api.Store
	ctrl    *Controller
	clock   *testClock
	ring    *events.Ring
	logs    *bytes.Buffer
	teamKey string
}

func newSecretArgRig(t *testing.T, ws string, args []string) *secretArgRig {
	t.Helper()
	skipIfNoTmux(t)
	store, sessMgr, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(256)
	sessMgr.Events, ctrl.Events = ring, ring
	logs := &bytes.Buffer{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	clock := newTestClock(time.Date(2026, 4, 18, 0, 0, 0, 0, time.UTC))
	ctrl.now = clock.Now

	root := realDir(t)
	stub := filepath.Join(root, "codex")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec sleep 300\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkspace(&api.Workspace{Name: ws, Root: root, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTeam(&api.Team{
		Name: "squad", Workspace: ws, Generation: 1,
		Roles: []api.Role{{Name: "worker", Replicas: 1, WorkDir: root, Runtime: api.Runtime{
			Name: "stub", Command: stub, Args: args,
		}}},
		ConvergencePosture: api.PostureConverge, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	return &secretArgRig{t: t, store: store, ctrl: ctrl, clock: clock, ring: ring, logs: logs, teamKey: ws + "/squad"}
}

// oneSeat runs a clean role's first pass and then writes the secret arg into
// the stored role, so the next spawn is the one under test.
func (r *secretArgRig) oneSeat() api.Session {
	r.t.Helper()
	r.ctrl.ReconcileOnce()
	seats := r.store.ListSessions()
	if len(seats) != 1 {
		r.t.Fatalf("setup: %d seats after the first pass, want 1", len(seats))
	}
	if err := r.store.UpdateTeam(r.teamKey, func(t *api.Team) error {
		t.Roles[0].Runtime.Args = []string{"-c", secretArgKey + "=" + secretArgSentinel}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	return seats[0]
}

func (r *secretArgRig) passes(n int) {
	for range n {
		r.clock.Advance(time.Minute)
		r.ctrl.ReconcileOnce()
	}
}

// wantRefused asserts that no seat was recorded or launched with the secret
// arg, that an event names the key, and that the value is in no event or log.
func (r *secretArgRig) wantRefused() {
	r.t.Helper()
	for _, s := range r.store.ListSessions() {
		if slices.ContainsFunc(s.Runtime.Args, func(a string) bool { return strings.Contains(a, secretArgSentinel) }) {
			r.t.Errorf("session %s was recorded with the secret arg", s.Key())
		}
	}
	named := false
	for _, e := range r.ring.Snapshot(events.Filter{}, 256) {
		named = named || strings.Contains(e.Message, secretArgKey)
		if strings.Contains(e.Message, secretArgSentinel) {
			r.t.Errorf("event %s carries the value", e.Kind)
		}
	}
	if !named {
		r.t.Errorf("no event names the refused key %s", secretArgKey)
	}
	if strings.Contains(r.logs.String(), secretArgSentinel) {
		r.t.Error("the log carries the value")
	}
}

func TestFirstSpawnRefusesSecretBearingCodexArgs(t *testing.T) {
	r := newSecretArgRig(t, secretArgWS+"-first", []string{"-c", secretArgKey + "=" + secretArgSentinel})
	r.passes(1)
	r.wantRefused()
}

func TestRestartRefusesSecretBearingCodexArgs(t *testing.T) {
	r := newSecretArgRig(t, secretArgWS+"-restart", nil)
	victim := r.oneSeat()
	team, err := r.store.GetTeam(r.teamKey)
	if err != nil {
		t.Fatal(err)
	}
	role := team.Roles[0]
	r.ctrl.restartSession(&victim, &team, &role)
	r.clock.Advance(30 * time.Minute)
	r.passes(2)
	r.wantRefused()
}

func TestReplaceRefusesSecretBearingCodexArgs(t *testing.T) {
	r := newSecretArgRig(t, secretArgWS+"-replace", nil)
	seat := r.oneSeat()
	if err := r.ctrl.ReplaceSession(r.teamKey, seat.Key(), ShiftOpts{NoHandoff: true}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	r.passes(3)
	r.wantRefused()
}

func TestShiftSuccessorRefusesSecretBearingCodexArgs(t *testing.T) {
	r := newSecretArgRig(t, secretArgWS+"-shift", nil)
	r.oneSeat()
	if err := r.ctrl.InitiateShift(r.teamKey, "worker"); err != nil {
		t.Fatalf("shift: %v", err)
	}
	r.passes(3)
	r.wantRefused()
}
