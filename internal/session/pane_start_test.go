package session

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/childproof"
	"github.com/arcavenae/marvel/internal/tmux"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// A pane's pid is saved with the kernel's start time for it, and the start is
// never left beside a pid or a pane it does not belong to.

// startDriver is the fake with a pane pid that can fail or change.
type startDriver struct {
	*fake.Driver
	reads    int
	moveFrom int // from this PanePID call on, the pane answers another pid
	blankPID bool
	noStatus bool // the pane's state cannot be read
}

func (d *startDriver) PaneStatus(p string) (tmux.PaneStatus, error) {
	if d.noStatus {
		return tmux.PaneStatus{}, errors.New("pane state not read")
	}
	return d.Driver.PaneStatus(p)
}

func (d *startDriver) PanePID(p string) (int, error) {
	d.reads++
	pid, err := d.Driver.PanePID(p)
	if d.moveFrom > 0 && d.reads >= d.moveFrom {
		pid++
	}
	return pid, err
}

func (d *startDriver) ListPanes(s string) ([]tmux.PaneInfo, error) {
	panes, err := d.Driver.ListPanes(s)
	if d.blankPID {
		for i := range panes {
			panes[i].PID = ""
		}
	}
	return panes, err
}

// NewSession takes a session that is already there, as the real driver does.
func (d *startDriver) NewSession(name string) error {
	if have, _ := d.ListSessions(); slices.Contains(have, name) {
		return nil
	}
	return d.Driver.NewSession(name)
}

const startWS = "start-ws"

func startManager(t *testing.T) (*Manager, *startDriver, *api.Store) {
	t.Helper()
	store := api.NewStore()
	d := &startDriver{Driver: fake.New()}
	mgr := NewManager(store, d)
	mgr.startOf = func(pid int) (string, error) {
		if pid <= 0 {
			return "", errors.New("no process")
		}
		return fmt.Sprintf("start-of-%d", pid), nil
	}
	if err := store.CreateWorkspace(&api.Workspace{Name: startWS}); err != nil {
		t.Fatal(err)
	}
	return mgr, d, store
}

func startSession() *api.Session {
	return &api.Session{
		Name: "a-0", Workspace: startWS, Team: "agents", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}
}

func created(t *testing.T, mgr *Manager, store *api.Store, sess *api.Session) api.Session {
	t.Helper()
	if err := mgr.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}
	return stored(t, store, sess.Key())
}

func stored(t *testing.T, store *api.Store, key string) api.Session {
	t.Helper()
	s, err := store.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func setStart(t *testing.T, store *api.Store, key, start string) {
	t.Helper()
	if err := store.UpdateSession(key, func(s *api.Session) error {
		s.PanePIDStart = start
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchRecordsThePaneStart(t *testing.T) {
	mgr, _, store := startManager(t)
	got := created(t, mgr, store, startSession())
	if want := fmt.Sprintf("start-of-%d", got.PID); got.PanePIDStart != want {
		t.Errorf("PanePIDStart = %q, want %q", got.PanePIDStart, want)
	}
}

// The same name made again carries the new pane's start, not the old one's.
func TestASessionMadeAgainRecordsTheNewPaneStart(t *testing.T) {
	mgr, _, store := startManager(t)
	first := created(t, mgr, store, startSession())
	if err := mgr.Delete(first.Key()); err != nil {
		t.Fatal(err)
	}
	second := created(t, mgr, store, startSession())
	if want := fmt.Sprintf("start-of-%d", second.PID); second.PID == first.PID || second.PanePIDStart != want {
		t.Errorf("second = pid %d start %q, first pid %d, want a new pid with start %q",
			second.PID, second.PanePIDStart, first.PID, want)
	}
}

func TestAdoptionRecordsThePaneStart(t *testing.T) {
	mgr, _, store := startManager(t)
	got := created(t, mgr, store, startSession())
	setStart(t, store, got.Key(), "")

	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}

	if s, want := stored(t, store, got.Key()), fmt.Sprintf("start-of-%d", got.PID); s.PanePIDStart != want {
		t.Errorf("PanePIDStart after adoption = %q, want %q", s.PanePIDStart, want)
	}
}

// A pid that changes between the two reads leaves the start unsaved: at launch
// and at adoption.
func TestAChangingPanePIDSavesNoStart(t *testing.T) {
	mgr, d, store := startManager(t)
	d.moveFrom = 2
	got := created(t, mgr, store, startSession())
	if d.reads < 2 {
		t.Errorf("launch read the pane pid %d times, want it read again after the start", d.reads)
	}
	if got.PanePIDStart != "" {
		t.Errorf("launch saved %q for a pid that changed", got.PanePIDStart)
	}
	setStart(t, store, got.Key(), "stale")
	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}
	if s := stored(t, store, got.Key()); s.PanePIDStart != "" {
		t.Errorf("adoption left %q for a pid that changed", s.PanePIDStart)
	}
}

func TestAFailedPIDReadAtAdoptionClearsTheStart(t *testing.T) {
	mgr, d, store := startManager(t)
	got := created(t, mgr, store, startSession())
	setStart(t, store, got.Key(), "stale")
	d.blankPID = true

	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}

	if s := stored(t, store, got.Key()); s.PanePIDStart != "" {
		t.Errorf("PanePIDStart = %q after an unread pid, want none", s.PanePIDStart)
	}
}

// Every way a pane is found gone drops the start with the pane.
func TestAPaneFoundGoneDropsItsStart(t *testing.T) {
	for _, tc := range []struct {
		name     string
		headless bool
		end      func(d *startDriver, pane string)
	}{
		{"crashed", false, func(d *startDriver, pane string) { _ = d.KillPane(pane) }},
		{"headless exit 0", true, func(d *startDriver, pane string) { d.Exit(pane, "0") }},
		{"configuration error", true, func(d *startDriver, pane string) { d.Exit(pane, api.ExitConfig) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, d, store := startManager(t)
			got := created(t, mgr, store, startSession())
			if tc.headless {
				if err := store.UpdateSession(got.Key(), func(s *api.Session) error {
					s.Runtime.Mode = api.RuntimeModeHeadless
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			setStart(t, store, got.Key(), "recorded")
			tc.end(d, got.PaneID)

			mgr.ReapDead()

			if s := stored(t, store, got.Key()); s.PaneID != "" || s.PanePIDStart != "" {
				t.Errorf("pane %q start %q, want both empty", s.PaneID, s.PanePIDStart)
			}
		})
	}
}

// With no reader set, the manager reads the kernel, in the form the daemon
// compares.
func TestTheShippedPaneStartReaderReadsTheKernel(t *testing.T) {
	want, err := childproof.New().Identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewManager(api.NewStore(), fake.New()).paneStart(os.Getpid())
	if err != nil || got != want.Start {
		t.Errorf("paneStart = %q, %v, want %q", got, err, want.Start)
	}
}

// adoptedWith launches a seat, puts saved as its start, has the kernel answer
// "another" for its pid, and adopts. It returns the start then held.
func adoptedWith(t *testing.T, saved string, dead bool) string {
	t.Helper()
	mgr, d, store := startManager(t)
	got := created(t, mgr, store, startSession())
	setStart(t, store, got.Key(), saved)
	if dead {
		d.Exit(got.PaneID, "0")
	}
	mgr.startOf = func(int) (string, error) { return "another", nil }
	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}
	return stored(t, store, got.Key()).PanePIDStart
}

// A saved start for the same pane pid stands, whether or not the pane is alive.
func TestAdoptionKeepsASavedStartForTheSamePID(t *testing.T) {
	for name, dead := range map[string]bool{"live pane": false, "dead pane": true} {
		t.Run(name, func(t *testing.T) {
			if got := adoptedWith(t, "saved", dead); got != "saved" {
				t.Errorf("PanePIDStart = %q, want the saved one", got)
			}
		})
	}
}

// A dead pane gets no start it did not have. A live one without a start, as
// after an upgrade, still gets one.
func TestAdoptionSavesNoStartForADeadPane(t *testing.T) {
	if got := adoptedWith(t, "", true); got != "" {
		t.Errorf("a dead pane was given the start %q", got)
	}
	if got := adoptedWith(t, "", false); got != "another" {
		t.Errorf("a live pane with no start got %q, want the one read", got)
	}
}

// A launch that saves no start says so, once, without the values.
func TestALaunchThatSavesNoPaneStartSaysSo(t *testing.T) {
	mgr, _, store := startManager(t)
	mgr.startOf = func(int) (string, error) { return "", errors.New("refused-7c") }
	logs := captureLog(t)

	got := created(t, mgr, store, startSession())
	// A launch that saves its start writes no such line.
	quiet, _, quietStore := startManager(t)
	if s := created(t, quiet, quietStore, &api.Session{
		Name: "saved-0", Workspace: startWS, Team: "agents", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}); s.PanePIDStart == "" || strings.Contains(logs.String(), s.Key()+": pane start not saved") {
		t.Errorf("a launch that saved %q wrote the line", s.PanePIDStart)
	}

	var said []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "pane start not saved") {
			said = append(said, line)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], got.Key()) {
		t.Fatalf("lines = %q, want one that names %s", said, got.Key())
	}
	if strings.Contains(said[0], "refused-7c") || strings.Contains(said[0], strconv.Itoa(got.PID)) {
		t.Errorf("the line holds a value: %q", said[0])
	}
}

// A saved start belongs to the pid it was saved with. A row with another pid,
// or none, is read afresh while the pane is alive and gets nothing once dead.
func TestAdoptionDoesNotKeepAStartSavedForAnotherPID(t *testing.T) {
	for name, storedPID := range map[string]func(pid int) int{
		"another pid": func(pid int) int { return pid + 100 },
		"no pid":      func(int) int { return 0 },
	} {
		for state, dead := range map[string]bool{"live": false, "dead": true} {
			t.Run(name+", "+state, func(t *testing.T) {
				mgr, d, store := startManager(t)
				got := created(t, mgr, store, startSession())
				if err := store.UpdateSession(got.Key(), func(s *api.Session) error {
					s.PID, s.PanePIDStart = storedPID(got.PID), "saved"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if dead {
					d.Exit(got.PaneID, "0")
				}
				mgr.startOf = func(int) (string, error) { return "another", nil }

				if _, _, err := mgr.AdoptOrLeave(); err != nil {
					t.Fatal(err)
				}

				want := "another"
				if dead {
					want = ""
				}
				if s := stored(t, store, got.Key()); s.PID != got.PID || s.PanePIDStart != want {
					t.Errorf("pid %d start %q, want pid %d start %q", s.PID, s.PanePIDStart, got.PID, want)
				}
			})
		}
	}
}

// A pane whose state cannot be read gets no start it did not have.
func TestAdoptionSavesNoStartWhereThePaneStateIsUnread(t *testing.T) {
	mgr, d, store := startManager(t)
	got := created(t, mgr, store, startSession())
	setStart(t, store, got.Key(), "")
	d.noStatus = true

	if _, _, err := mgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}

	if s := stored(t, store, got.Key()); s.PanePIDStart != "" {
		t.Errorf("PanePIDStart = %q with the pane state unread", s.PanePIDStart)
	}
}
