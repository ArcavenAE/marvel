package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/loginexpiry"
	"github.com/arcavenae/marvel/internal/register"
	"github.com/arcavenae/marvel/internal/tmux"
)

// fakeTmux is a script in place of tmux behind the daemon's driver, so a test
// states the exact bytes a listing returns. A listing of the whole server
// (list-panes -a) prints server; any other listing prints session.
type fakeTmux struct {
	t   *testing.T
	dir string
}

func newFakeTmux(t *testing.T, d *Daemon, server, session string) *fakeTmux {
	t.Helper()
	f := &fakeTmux{t: t, dir: t.TempDir()}
	f.put("server", server)
	f.put("session", session)
	f.put("exit", "0")
	script := "#!/bin/sh\ncd " + f.dir + " || exit 2\necho call >> calls\n" +
		"case \" $* \" in *\" -a \"*) /bin/cat server ;; *) /bin/cat session ;; esac\n" +
		"read -r code < exit\nexit \"$code\"\n"
	if err := os.WriteFile(filepath.Join(f.dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", f.dir)
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatal(err)
	}
	d.driver = driver
	return f
}

func (f *fakeTmux) put(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body+map[bool]string{true: "\n"}[name == "exit"]), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeTmux) calls() int {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return strings.Count(string(raw), "\n")
}

// paneLines is a listing's text for the given pane ids.
func paneLines(ids ...string) string {
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, "%s\t0\t\t\t1\n", id)
	}
	return b.String()
}

// paneFixture is the register fixture with a pane id on each named seat and a
// tmux that lists the given text, across the server and in any one session.
func paneFixture(t *testing.T, panes map[string]string, listing string) (*Daemon, *fakeTmux) {
	t.Helper()
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	for seat, pane := range panes {
		if err := d.store.UpdateSession(seat, func(s *api.Session) error {
			s.PaneID = pane
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return d, newFakeTmux(t, d, listing, listing)
}

const (
	seatWorker0 = "regws/squad-worker-g1-0"
	seatWorker1 = "regws/squad-worker-g1-1"
	seatPlain   = "regws/squad-plain-g1-0"
)

var twoSeats = map[string]string{seatWorker0: "%1", seatWorker1: "%2"}

// pane.alive says whether the seat's own pane was in the listing, as of the
// listing, and holds for 30 seconds. Only the seat's own id counts, not one
// that shares its start, and a seat with no pane is not measured.
func TestRegisterPaneAliveComesFromTheListing(t *testing.T) {
	d, f := paneFixture(t, twoSeats, paneLines("%1", "%20"))
	before := time.Now().UTC()
	rows, _ := getRegister(t, d)
	after := time.Now().UTC()

	for seat, want := range map[string]string{seatWorker0: "pane listed", seatWorker1: "pane not listed"} {
		got := rowFor(t, rows, seat).PaneAlive
		if got.Value != want || got.Source != "tmux-list" {
			t.Errorf("%s pane.alive = %+v, want %q from tmux-list", seat, got, want)
		}
		if got.ObservedAt.Before(before) || got.ObservedAt.After(after) ||
			!got.ValidUntil.Equal(got.ObservedAt.Add(30*time.Second)) {
			t.Errorf("%s pane.alive = %+v, want observed at the listing and held 30s", seat, got)
		}
	}
	wantCellUnmeasured(t, "pane.alive", rowFor(t, rows, seatPlain).PaneAlive)
	if f.calls() != 1 {
		t.Errorf("tmux was asked %d times, want 1", f.calls())
	}
}

// One read of the register lists the server once, for every workspace.
func TestRegisterListsTheServerOnceForAllWorkspaces(t *testing.T) {
	d, f := paneFixture(t, map[string]string{seatWorker0: "%1"}, paneLines("%1", "%7"))
	if err := d.store.CreateSession(&api.Session{Name: "other-g1-0", Workspace: "zzws", State: api.SessionRunning, PaneID: "%7"}); err != nil {
		t.Fatal(err)
	}
	rows, _ := getRegister(t, d)
	for _, seat := range []string{seatWorker0, "zzws/other-g1-0"} {
		if got := rowFor(t, rows, seat).PaneAlive; got.Value != "pane listed" {
			t.Errorf("%s pane.alive = %+v, want pane listed", seat, got)
		}
	}
	if f.calls() != 1 {
		t.Errorf("tmux was asked %d times, want 1", f.calls())
	}
}

// A listing that cannot be trusted says nothing about any pane: not there and
// not gone.
func TestRegisterPaneAliveAfterAnUnusableListingIsNotAReading(t *testing.T) {
	for _, tc := range []struct{ name, listing, exit string }{
		{"a failed command", "lost server\n", "1"},
		{"an empty listing", "", "0"},
		{"a blank line", "\n", "0"},
		{"a damaged row beside a good one", paneLines("%1") + "garbage\t0\t\t\t1\n", "0"},
		{"an id that is not digits", paneLines("%1", "%2x"), "0"},
		{"a bare percent sign", paneLines("%1", "%"), "0"},
		{"a cut last line", paneLines("%1") + "%2\t0", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, f := paneFixture(t, twoSeats, tc.listing)
			f.put("exit", tc.exit)
			rows, _ := getRegister(t, d)
			for seat := range twoSeats {
				wantCell(t, seat+" pane.alive", rowFor(t, rows, seat).PaneAlive, "", time.Time{}, time.Time{}, "tmux-unread")
			}
		})
	}
}

// A pane moved to another tmux session is still there.
func TestRegisterPaneAliveFindsAPaneMovedToAnotherSession(t *testing.T) {
	d, f := paneFixture(t, twoSeats, paneLines("%1", "%2"))
	f.put("session", paneLines("%1"))
	rows, _ := getRegister(t, d)
	if got := rowFor(t, rows, seatWorker1).PaneAlive; got.Value != "pane listed" {
		t.Errorf("pane.alive of the moved pane = %+v, want pane listed", got)
	}
}

// The log says once that the listing started failing and once that it
// stopped, not once for each read.
func TestRegisterLogsAListingFailureOnceForEachRun(t *testing.T) {
	d, f := paneFixture(t, twoSeats, "")
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(prev) })
	read := func() { getRegister(t, d) }

	read()
	read()
	f.put("server", paneLines("%1"))
	read()
	read()
	f.put("server", "")
	read()

	if got := strings.Count(out.String(), "register: tmux pane listing unusable"); got != 2 {
		t.Errorf("failure lines = %d, want 2\n%s", got, out.String())
	}
	if got := strings.Count(out.String(), "register: tmux pane listing usable again"); got != 1 {
		t.Errorf("recovery lines = %d, want 1\n%s", got, out.String())
	}
}

// registerClaudeSeat puts a fixture seat on claude with its own config directory.
func registerClaudeSeat(t *testing.T, d *Daemon, seat, configDir string) api.AccountKey {
	t.Helper()
	var key api.AccountKey
	if err := d.store.UpdateSession(seat, func(s *api.Session) error {
		s.Runtime.Name = "claude"
		s.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": configDir}
		key = api.AccountKeyOf(*s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return key
}

// Each seat's login.state is its own account's row in the login watch.
func TestRegisterLoginStateFollowsTheSeatsAccount(t *testing.T) {
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	d.logins = newLoginService(true, nil, d.store.ListSessions, nil)
	ok := registerClaudeSeat(t, d, seatWorker0, "/scratch/acct-a")
	lapsed := registerClaudeSeat(t, d, seatWorker1, "/scratch/acct-b")
	now := time.Now().UTC()
	d.logins.tracker.Observe(ok, loginexpiry.Reading{LoggedIn: true, ExpiresAt: now.Add(30 * 24 * time.Hour)}, nil, now)
	d.logins.tracker.Observe(lapsed, loginexpiry.Reading{}, nil, now)

	rows, _ := getRegister(t, d)
	wantCell(t, "login.state", rowFor(t, rows, seatWorker0).LoginState, "logged-in", now, now.Add(7*time.Hour), "login-status")
	wantCell(t, "login.state", rowFor(t, rows, seatWorker1).LoginState, "lapsed", now, now.Add(7*time.Hour), "login-status")
	// The fixture's third seat runs no claude.
	wantCellUnmeasured(t, "login.state", rowFor(t, rows, seatPlain).LoginState)
}

// With no reading, login.state names why.
func TestRegisterLoginStateWithoutAReading(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*Daemon, api.AccountKey)
		reason string
	}{
		{"watch off", func(*Daemon, api.AccountKey) {}, register.ReasonLoginWatchOff},
		{"not read yet", func(d *Daemon, _ api.AccountKey) {
			d.logins = newLoginService(true, nil, d.store.ListSessions, nil)
		}, register.ReasonLoginUnread},
		{"never readable", func(d *Daemon, k api.AccountKey) {
			d.logins = newLoginService(true, nil, d.store.ListSessions, nil)
			d.logins.tracker.Observe(k, loginexpiry.Reading{}, errors.New("exit status 1"), time.Now().UTC())
		}, register.ReasonLoginUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newHandlerDaemon(t)
			registerFixture(t, d)
			d.logins = nil
			key := registerClaudeSeat(t, d, seatWorker0, "/scratch/acct-a")
			tc.setup(d, key)
			rows, _ := getRegister(t, d)
			wantCell(t, "login.state", rowFor(t, rows, seatWorker0).LoginState, "", time.Time{}, time.Time{}, tc.reason)
		})
	}
}

// The watch's expiry and its run of failed reads reach the cell.
func TestRegisterLoginStateEndsWithTheExpiryOrTheFailure(t *testing.T) {
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	d.logins = newLoginService(true, nil, d.store.ListSessions, nil)
	expiring := registerClaudeSeat(t, d, seatWorker0, "/scratch/acct-a")
	failing := registerClaudeSeat(t, d, seatWorker1, "/scratch/acct-b")
	read := time.Now().UTC().Add(-time.Hour)
	expiry, failed := read.Add(30*time.Minute), read.Add(10*time.Minute)
	d.logins.tracker.Observe(expiring, loginexpiry.Reading{LoggedIn: true, ExpiresAt: expiry}, nil, read)
	d.logins.tracker.Observe(failing, loginexpiry.Reading{LoggedIn: true, ExpiresAt: read.Add(30 * 24 * time.Hour)}, nil, read)
	d.logins.tracker.Observe(failing, loginexpiry.Reading{}, errors.New("exit status 1"), failed)

	rows, _ := getRegister(t, d)
	wantCell(t, "login.state", rowFor(t, rows, seatWorker0).LoginState, "expiring", read, expiry, "login-status")
	wantCell(t, "login.state", rowFor(t, rows, seatWorker1).LoginState, "logged-in", read, failed, "login-status")
}
