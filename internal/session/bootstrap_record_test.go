package session

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/buildversion"
	"github.com/arcavenae/marvel/internal/runtime"
)

// The launch keeps what the bootstrap reported, with when and by which marvel.
func TestPlanLaunchRecordsTheBootstrapResult(t *testing.T) {
	t.Parallel()
	steps := []runtime.Step{{Name: "trust", Lever: "file", Outcome: runtime.OutcomeDegraded, Reason: "locked"}}
	spy := &bootSpy{res: runtime.BootstrapResult{Outcome: runtime.OutcomeDegraded, Steps: steps, Lost: []string{"hooks"}}}
	mgr, sess := bootManager(t, spy)
	before := time.Now().Add(-time.Second)

	mgr.planLaunch(sess)
	got := sess.Bootstrap
	if got == nil {
		t.Fatal("the session holds no bootstrap record")
	}
	if got.Outcome != api.BootstrapDegraded || !reflect.DeepEqual(got.Steps, steps) || !reflect.DeepEqual(got.Lost, []string{"hooks"}) {
		t.Errorf("record = %+v, want the adapter's degraded result", got)
	}
	if got.LaunchedAt.Before(before) || got.MarvelVersion != buildversion.Version() {
		t.Errorf("launched at %v by %q, want now by %q", got.LaunchedAt, got.MarvelVersion, buildversion.Version())
	}
}

// A codex-like answer says in words that the preparation is not recorded here.
func TestPlanLaunchSaysWhereAnElsewhereOutcomeIs(t *testing.T) {
	t.Parallel()
	mgr, sess := bootManager(t, &bootSpy{res: runtime.BootstrapResult{Outcome: runtime.OutcomeElsewhere}})
	mgr.planLaunch(sess)
	if got := sess.Bootstrap; got == nil || got.Outcome != api.BootstrapElsewhere || !strings.Contains(got.Detail, "not recorded here") {
		t.Errorf("record = %+v, want elsewhere with a detail saying it is not recorded here", got)
	}
}

// An adapter that prepares nothing is recorded as none, with no detail.
func TestPlanLaunchRecordsNoneWithoutADetail(t *testing.T) {
	t.Parallel()
	mgr, sess := bootManager(t, &bootSpy{res: runtime.BootstrapResult{Outcome: runtime.OutcomeNone}})
	mgr.planLaunch(sess)
	if got := sess.Bootstrap; got == nil || got.Outcome != api.BootstrapNone || got.Detail != "" {
		t.Errorf("record = %+v, want none with no detail", got)
	}
}

type brokenPrepare struct{ bootSpy }

func (b *brokenPrepare) Prepare(*runtime.LaunchContext) (*runtime.LaunchResult, error) {
	return nil, errors.New("cannot compose")
}

// A Prepare that fails after the bootstrap ran keeps the record, and a launch
// that reaches no adapter drops a previous one.
func TestBootstrapRecordFollowsTheLaunch(t *testing.T) {
	t.Parallel()
	spy := &brokenPrepare{bootSpy{res: runtime.BootstrapResult{Outcome: runtime.OutcomeDone}}}
	mgr, sess := bootManager(t, &spy.bootSpy)
	mgr.adapters.Register(spy)

	mgr.planLaunch(sess)
	if sess.Bootstrap == nil || sess.Bootstrap.Outcome != api.BootstrapDone {
		t.Errorf("record after the fallback = %+v, want done", sess.Bootstrap)
	}
	sess.Team = "nobody"
	mgr.planLaunch(sess)
	if sess.Bootstrap != nil {
		t.Errorf("record after a launch with no adapter = %+v, want none kept", sess.Bootstrap)
	}
}

func TestCommitLaunchRecordKeepsTheBootstrap(t *testing.T) {
	t.Parallel()
	rec := &api.SessionBootstrap{Outcome: api.BootstrapDegraded}
	live := &api.Session{}
	commitLaunchRecord(live, &api.Session{Bootstrap: rec}, "%1", 1)
	if live.Bootstrap != rec {
		t.Errorf("live record = %+v, want the launch's", live.Bootstrap)
	}
	// A relaunch that reached no adapter leaves no record behind.
	commitLaunchRecord(live, &api.Session{}, "%2", 2)
	if live.Bootstrap != nil {
		t.Errorf("live record after a launch with none = %+v, want none", live.Bootstrap)
	}
}

// The record is on the stored session after a spawn, and an adopted pane with
// none reads unknown, while one that has a record keeps it. This needs tmux.
func TestBootstrapRecordThroughCreateAndAdopt(t *testing.T) {
	r := newContainerRig(t, "test-boot-record", api.PlacementLocalhost, api.Role{Name: "seat", Replicas: 1})
	spy := &bootSpy{res: runtime.BootstrapResult{Outcome: runtime.OutcomeElsewhere}}
	r.mgr.adapters.Register(spy)
	sess := r.session("bootspy")
	if err := r.mgr.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}
	stored := func() api.Session {
		t.Helper()
		got, err := r.store.GetSession(sess.Key())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := stored().Bootstrap; got == nil || got.Outcome != api.BootstrapElsewhere {
		t.Fatalf("stored record = %+v, want elsewhere", got)
	}

	if _, _, err := r.mgr.AdoptOrLeave(); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if got := stored().Bootstrap; got == nil || got.Outcome != api.BootstrapElsewhere {
		t.Errorf("record after adopting = %+v, want it kept", got)
	}

	if err := r.store.UpdateSession(sess.Key(), func(s *api.Session) error { s.Bootstrap = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.mgr.AdoptOrLeave(); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if got := stored().Bootstrap; got == nil || got.Outcome != api.BootstrapUnknown || got.Detail != "adopted, outcome unknown" {
		t.Errorf("record after adopting with none = %+v, want adopted, outcome unknown", got)
	}
}
