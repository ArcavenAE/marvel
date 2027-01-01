package session

import (
	"errors"
	"os"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
)

// bootSpy is an adapter whose bootstrap reports what the test says, and that
// would launch a working command if the launch went on.
type bootSpy struct {
	res      runtime.BootstrapResult
	err      error
	dirs     []string
	prepared int
}

func (*bootSpy) Name() string { return "bootspy" }

func (b *bootSpy) Bootstrap(_ *runtime.LaunchContext, dir string) (runtime.BootstrapResult, error) {
	b.dirs = append(b.dirs, dir)
	return b.res, b.err
}

func (b *bootSpy) Prepare(*runtime.LaunchContext) (*runtime.LaunchResult, error) {
	b.prepared++
	return &runtime.LaunchResult{Command: "sleep 300"}, nil
}

func (*bootSpy) ProjectionFor(*runtime.LaunchContext, string) runtime.ProjectionTarget {
	return runtime.ProjectionTarget{}
}

func bootManager(t *testing.T, spy *bootSpy) (*Manager, *api.Session) {
	t.Helper()
	mgr := &Manager{
		store:         api.NewStore(),
		adapters:      runtime.NewRegistry(),
		ProjectionDir: t.TempDir(),
		Events:        events.NewRing(16),
	}
	mgr.adapters.Register(spy)
	m, err := api.ParseManifestBytes([]byte(sprintfManifest("")))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatalf("apply: %v", err)
	}
	sess := sessionFor("reviewer", "bootspy")
	sess.WorkDir = t.TempDir()
	return mgr, sess
}

// A refusal stops the plan before Prepare, so nothing falls back to a command.
func TestPlanLaunchStopsAtABootstrapRefusal(t *testing.T) {
	t.Parallel()
	spy := &bootSpy{err: &runtime.BootstrapRefusal{Step: "trust", Reason: "cannot be set"}}
	mgr, sess := bootManager(t, spy)

	plan := mgr.planLaunch(sess)
	if plan.bootstrapRefusal == nil {
		t.Error("bootstrapRefusal is nil, want the adapter's refusal")
	}
	if plan.command != "" {
		t.Errorf("command = %q, want none for a refused launch", plan.command)
	}
	if spy.prepared != 0 {
		t.Errorf("Prepare ran %d times after a refusal, want 0", spy.prepared)
	}
}

// The bootstrap gets the session's directory, and an error beside a done result
// degrades the launch without stopping it.
func TestPlanLaunchRunsTheBootstrapInTheSessionDirectory(t *testing.T) {
	t.Parallel()
	spy := &bootSpy{res: runtime.BootstrapResult{Outcome: runtime.OutcomeDone}, err: errors.New("config is locked")}
	mgr, sess := bootManager(t, spy)

	plan := mgr.planLaunch(sess)
	if len(spy.dirs) != 1 || spy.dirs[0] != sess.WorkDir {
		t.Errorf("bootstrap ran for %q, want once for %q", spy.dirs, sess.WorkDir)
	}
	if plan.bootstrapRefusal != nil || spy.prepared != 1 || plan.command == "" {
		t.Errorf("refusal = %v, prepared = %d, command = %q, want a launch", plan.bootstrapRefusal, spy.prepared, plan.command)
	}
}

// A session with no directory starts where the daemon runs, and that is the
// directory the bootstrap is given.
func TestPlanLaunchGivesTheBootstrapTheResolvedDirectory(t *testing.T) {
	t.Parallel()
	spy := &bootSpy{res: runtime.BootstrapResult{Outcome: runtime.OutcomeDone}}
	mgr, sess := bootManager(t, spy)
	sess.WorkDir = ""
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	mgr.planLaunch(sess)
	if len(spy.dirs) != 1 || spy.dirs[0] != here {
		t.Errorf("bootstrap ran for %q, want once for %q", spy.dirs, here)
	}
}

// Create refuses the spawn: no session record, one standing refusal. This needs
// tmux.
func TestCreateRefusesWhenTheBootstrapRefuses(t *testing.T) {
	r := newContainerRig(t, "test-boot-refusal", api.PlacementLocalhost, api.Role{Name: "seat", Replicas: 1})
	spy := &bootSpy{err: &runtime.BootstrapRefusal{Step: "trust", Reason: "cannot be set"}}
	r.mgr.adapters.Register(spy)
	sess := r.session("bootspy")

	err := r.mgr.Create(sess)
	if err == nil || !errors.Is(err, ErrPlacementRefused) {
		t.Fatalf("Create = %v, want an error wrapping ErrPlacementRefused", err)
	}
	if _, gerr := r.store.GetSession(sess.Key()); gerr == nil {
		t.Error("a refused spawn left a session record")
	}
	standing := r.mgr.PlacementRefusals()
	if len(standing) != 1 || standing[0].Reason != RefusalBootstrap || standing[0].Role != "seat" {
		t.Fatalf("standing refusals = %+v, want one with reason %q for role seat", standing, RefusalBootstrap)
	}

	// The refusal is dropped once a bootstrap lets the spawn through.
	spy.err, spy.res = nil, runtime.BootstrapResult{Outcome: runtime.OutcomeDone}
	if err := r.mgr.Create(r.session("bootspy")); err != nil {
		t.Fatalf("Create after the cause is gone: %v", err)
	}
	if standing := r.mgr.PlacementRefusals(); len(standing) != 0 {
		t.Errorf("standing refusals = %+v, want none after a spawn", standing)
	}
}

// A role that is gone, or wants no spawn, keeps no bootstrap refusal.
func TestClearPlacementRefusalDropsABootstrapRefusal(t *testing.T) {
	t.Parallel()
	mgr, sess := bootManager(t, &bootSpy{})
	_ = mgr.refuseBootstrap(sess, &runtime.BootstrapRefusal{Step: "trust", Reason: "cannot be set"})
	mgr.ClearPlacementRefusal(sess.Workspace, sess.Team, sess.Role)
	if standing := mgr.PlacementRefusals(); len(standing) != 0 {
		t.Errorf("standing refusals = %+v, want none", standing)
	}
}
