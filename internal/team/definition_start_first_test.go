package team

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// A health restart of a definition role starts the new seat first and ends the
// old one only when that worked. These run the real session manager.

type restartHost struct {
	mu       sync.Mutex
	root     string
	accepted []config.AcceptedLibrary
	spawnLog string
}

func (h *restartHost) Roots() ([]string, error) { return []string{h.root}, nil }
func (*restartHost) Tool(string) (string, bool) { return "", false }
func (*restartHost) Var(string) (string, bool)  { return "", false }
func (*restartHost) MarvelVersion() string      { return "dev" }
func (h *restartHost) Accepted() ([]config.AcceptedLibrary, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepted, nil
}

func (h *restartHost) SpawnLog() (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.spawnLog, nil
}

func (h *restartHost) set(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f()
}

func newRestartHost(t *testing.T) *restartHost {
	t.Helper()
	const text = "# builder\nBuild what is asked.\n"
	const name, version = "acme-roles", "2026-11-01-ecc28ac"
	root := t.TempDir()
	dir := filepath.Join(root, name, version)
	sum := sha256.Sum256([]byte(text))
	zero := strings.Repeat("0", 64)
	write := func(rel, body string) {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("roles/builder.md", text)
	write("company.toml", fmt.Sprintf(`name = %q
version = %q
kind = "definitions"
schema = 1
requires_marvel = "0.9.0"
definition_schema = 1
source = { url = "https://example.invalid/acme-roles.git", contents_tree = "0123456789012345678901234567890123456789", commit = "ecc28ac" }

[[definitions]]
id = "role/builder"
version = "1.0.0"
status = "ratified"
sha256 = %q
slice = "sha256:%s"
border = "sha256:%s"
`, name, version, hex.EncodeToString(sum[:]), zero, zero))
	if err := os.Symlink(version, filepath.Join(root, name, "current")); err != nil {
		t.Fatal(err)
	}
	hash, err := company.TreeHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &restartHost{
		root: root, spawnLog: filepath.Join(t.TempDir(), "spawn.log"),
		accepted: []config.AcceptedLibrary{{Name: name, Version: version, Hash: hash}},
	}
}

type refusingDriver struct {
	*fake.Driver
	refuse atomic.Bool
	down   atomic.Bool
}

// NewSession accepts a session that exists, as the tmux driver does.
func (d *refusingDriver) NewSession(name string) error {
	if d.down.Load() {
		return errors.New("tmux did not answer")
	}
	if names, err := d.ListSessions(); err == nil && slices.Contains(names, name) {
		return nil
	}
	return d.Driver.NewSession(name)
}

func (d *refusingDriver) NewPaneAt(sess, command, title, dir string, envs map[string]string, keep bool) (string, error) {
	if d.refuse.Load() {
		return "", errors.New("tmux refused the pane")
	}
	return d.Driver.NewPaneAt(sess, command, title, dir, envs, keep)
}

type restartFixture struct {
	t      *testing.T
	store  *api.Store
	ctrl   *Controller
	host   *restartHost
	driver *refusingDriver
	ring   *events.Ring
}

const restartWS, restartTeam = "def-restart", "def-restart/squad"

// startedDefinition is a team whose definition role runs replicas seats.
func startedDefinition(t *testing.T, replicas int) (*restartFixture, []api.Session) {
	t.Helper()
	f := &restartFixture{
		t: t, store: api.NewStore(), host: newRestartHost(t),
		driver: &refusingDriver{Driver: fake.New()}, ring: events.NewRing(0),
	}
	mgr := session.NewManager(f.store, f.driver)
	mgr.ProjectionDir = t.TempDir()
	if err := os.Chmod(mgr.ProjectionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.Libraries = f.host
	mgr.Events = f.ring
	f.ctrl = NewController(f.store, mgr)
	f.ctrl.Events = f.ring
	createTeamFixture(t, f.store, restartWS, "squad", []api.Role{{
		Name: "builder", Replicas: replicas, Definition: "role/builder",
		RestartPolicy: api.RestartAlways,
		Runtime:       api.Runtime{Name: "claude", Command: "claude"},
		HealthCheck:   &api.HealthCheck{Type: api.HealthCheckHeartbeat, Timeout: time.Hour, FailureThreshold: 1},
	}})
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error { tm.Company = "acme-roles"; return nil }); err != nil {
		t.Fatal(err)
	}
	if !f.passUntil(func() bool {
		rows := f.seats()
		for _, row := range rows {
			if row.State != api.SessionRunning {
				return false
			}
		}
		return len(rows) == replicas
	}) {
		t.Fatalf("control: %d seats started, want %d", len(f.seats()), replicas)
	}
	return f, f.seats()
}

func (f *restartFixture) seats() []api.Session {
	return f.store.ListSessionsByTeamRole(restartWS, "squad", "builder")
}

// passUntil runs controller passes, letting the library check finish between
// them, until done or two seconds.
func (f *restartFixture) passUntil(done func() bool) bool {
	for i := 0; i < 100; i++ {
		f.ctrl.ReconcileOnce()
		if done() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func (f *restartFixture) passes(n int) {
	for i := 0; i < n; i++ {
		f.ctrl.ReconcileOnce()
		time.Sleep(20 * time.Millisecond)
	}
}

func (f *restartFixture) sicken(key string) {
	f.t.Helper()
	if err := f.store.UpdateSession(key, func(s *api.Session) error {
		s.LastHeartbeat = time.Now().UTC().Add(-2 * time.Hour)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *restartFixture) restarts() int {
	return f.ctrl.getRoleHealth(restartTeam + "/builder").RestartCount
}

// kept wants the old seat alone, with no restart counted.
func (f *restartFixture) kept(old api.Session) {
	f.t.Helper()
	rows := f.seats()
	if len(rows) != 1 || rows[0].Key() != old.Key() {
		f.t.Fatalf("seats = %v, want the old seat %s alone", keysOf(rows), old.Key())
	}
	if n := f.restarts(); n != 0 {
		f.t.Errorf("restarts counted = %d, want 0", n)
	}
}

func keysOf(rows []api.Session) []string {
	var out []string
	for _, s := range rows {
		out = append(out, s.Key())
	}
	return out
}

func TestAFailedStartKeepsTheOldSeat(t *testing.T) {
	for name, breakIt := range map[string]func(*testing.T, *restartFixture){
		"refused library": func(_ *testing.T, f *restartFixture) { f.host.set(func() { f.host.accepted = nil }) },
		"spawn log": func(t *testing.T, f *restartFixture) {
			dir := t.TempDir()
			f.host.set(func() { f.host.spawnLog = dir })
		},
		"tmux":         func(_ *testing.T, f *restartFixture) { f.driver.refuse.Store(true) },
		"tmux session": func(_ *testing.T, f *restartFixture) { f.driver.down.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			f, seats := startedDefinition(t, 1)
			breakIt(t, f)
			before := len(f.ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 100))
			f.sicken(seats[0].Key())
			f.passes(15)
			f.kept(seats[0])
			after := f.ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 100)
			if n := len(after) - before; n != 1 {
				t.Errorf("refusal events over 15 passes = %d, want one", n)
			}
		})
	}
}

// restarted waits for one new seat in place of old.
func (f *restartFixture) restarted(old api.Session) api.Session {
	f.t.Helper()
	if !f.passUntil(func() bool {
		rows := f.seats()
		return len(rows) == 1 && rows[0].Key() != old.Key()
	}) {
		f.t.Fatalf("seats = %v, want one new seat in place of %s", keysOf(f.seats()), old.Key())
	}
	return f.seats()[0]
}

func TestAGoodStartLeavesOnlyTheNewSeatAndTheWindowSpacesTheNext(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	f.sicken(seats[0].Key())
	next := f.restarted(seats[0])
	if next.Predecessor != seats[0].Key() {
		t.Errorf("predecessor = %q, want %s", next.Predecessor, seats[0].Key())
	}
	if n := f.restarts(); n != 1 {
		t.Errorf("restarts counted = %d, want 1", n)
	}
	f.sicken(next.Key())
	f.passes(5)
	rows := f.seats()
	if len(rows) != 1 || rows[0].Key() != next.Key() || f.restarts() != 1 {
		t.Errorf("seats = %v, restarts = %d, want the new seat held for its window", keysOf(rows), f.restarts())
	}
	// Once the window has passed the seat is restarted: it is still checked.
	f.ctrl.now = func() time.Time { return time.Now().UTC().Add(time.Hour) }
	f.restarted(next)
	if n := f.restarts(); n != 2 {
		t.Errorf("restarts counted = %d, want 2", n)
	}
}

func TestAnUnhealthySeatOfTwoIsTheOneReplaced(t *testing.T) {
	f, seats := startedDefinition(t, 2)
	f.sicken(seats[0].Key())
	if !f.passUntil(func() bool {
		rows := f.seats()
		for _, s := range rows {
			if s.Key() == seats[0].Key() {
				return false
			}
		}
		return len(rows) == 2
	}) {
		t.Fatalf("seats = %v, want %s replaced", keysOf(f.seats()), seats[0].Key())
	}
	if _, err := f.store.GetSession(seats[1].Key()); err != nil {
		t.Errorf("the healthy seat is gone: %v", err)
	}
	if n := f.restarts(); n != 1 {
		t.Errorf("restarts counted = %d, want 1", n)
	}
}

func TestAnOldSeatThatCannotBeDeletedIsShed(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	var failed atomic.Bool
	f.ctrl.seats.remove = func(key string) error {
		if failed.CompareAndSwap(false, true) {
			return errors.New("delete failed")
		}
		return f.ctrl.sessMgr.Delete(key)
	}
	f.sicken(seats[0].Key())
	// A running surplus seat is asked for a handoff before it is ended.
	if !f.passUntil(func() bool {
		tm, err := f.store.GetTeam(restartTeam)
		if err != nil {
			f.t.Fatal(err)
		}
		_, asked := tm.Retiring[seats[0].Key()]
		return asked
	}) {
		t.Fatalf("seats = %v, want %s asked to retire", keysOf(f.seats()), seats[0].Key())
	}
	f.ctrl.now = func() time.Time { return time.Now().UTC().Add(10 * time.Minute) }
	f.restarted(seats[0])
	if !failed.Load() {
		t.Error("control: the restart's delete was not the one that failed")
	}
}

// leftAlone asks for a restart of the seat and wants nothing started or ended.
func (f *restartFixture) leftAlone(sess api.Session, mutate func(*api.Team)) {
	f.t.Helper()
	tm, err := f.store.GetTeam(restartTeam)
	if err != nil {
		f.t.Fatal(err)
	}
	mutate(&tm)
	f.ctrl.mu.Lock()
	f.ctrl.restartSession(&sess, &tm, &tm.Roles[0])
	f.ctrl.mu.Unlock()
	f.kept(sess)
}

func TestNoRestartStartsOverAHold(t *testing.T) {
	for name, hold := range map[string]func(*restartFixture, api.Session) func(*api.Team){
		"bus gate": func(f *restartFixture, _ api.Session) func(*api.Team) {
			f.ctrl.BusGate = func() (bool, string) { return false, "broker down" }
			return func(*api.Team) {}
		},
		"held posture": func(_ *restartFixture, _ api.Session) func(*api.Team) {
			return func(tm *api.Team) { tm.ConvergencePosture = api.PostureHold }
		},
		"standing replacement": func(_ *restartFixture, s api.Session) func(*api.Team) {
			return func(tm *api.Team) {
				tm.Replacements = map[string]api.Replacement{s.Key(): {Predecessor: s.Key(), Successor: "x", Role: "builder"}}
			}
		},
		"shift": func(_ *restartFixture, _ api.Session) func(*api.Team) {
			return func(tm *api.Team) {
				tm.Shift = api.ShiftState{Phase: api.ShiftLaunching, OldGeneration: 1, Roles: []string{"builder"}}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, seats := startedDefinition(t, 1)
			change := hold(f, seats[0])
			// A check that has passed, so only the hold can stop the start.
			f.ctrl.mu.Lock()
			_ = f.ctrl.sessMgr.Create(&api.Session{Name: "squad-builder-g1-9", Workspace: restartWS, Team: "squad", Role: "builder", Generation: 1, Definition: "role/builder", Runtime: api.Runtime{Name: "claude", Command: "claude"}})
			f.ctrl.mu.Unlock()
			time.Sleep(200 * time.Millisecond)
			f.leftAlone(seats[0], change)
		})
	}
}
