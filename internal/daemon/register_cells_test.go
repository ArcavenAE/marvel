package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/loginexpiry"
	"github.com/arcavenae/marvel/internal/register"
	"github.com/arcavenae/marvel/internal/tmux"
)

// paneFixture is the register fixture with a pane id on each named seat and a
// pane listing the test controls. It counts the listings asked for.
func paneFixture(t *testing.T, panes map[string]string, listed []tmux.PaneInfo, err error) (*Daemon, *[]string) {
	t.Helper()
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	for seat, pane := range panes {
		if uerr := d.store.UpdateSession(seat, func(s *api.Session) error {
			s.PaneID = pane
			return nil
		}); uerr != nil {
			t.Fatal(uerr)
		}
	}
	var asked []string
	d.listPanes = func(session string) ([]tmux.PaneInfo, error) {
		asked = append(asked, session)
		return listed, err
	}
	return d, &asked
}

const (
	seatWorker0 = "regws/squad-worker-g1-0"
	seatWorker1 = "regws/squad-worker-g1-1"
	seatPlain   = "regws/squad-plain-g1-0"
)

// pane.alive says whether the seat's own pane was in the listing, as of the
// listing, and holds for 30 seconds. A seat with no pane is not measured, and
// one tmux session is listed once for all its seats.
func TestRegisterPaneAliveComesFromTheListing(t *testing.T) {
	d, asked := paneFixture(t,
		map[string]string{seatWorker0: "%1", seatWorker1: "%2"},
		[]tmux.PaneInfo{{ID: "%1"}, {ID: "%20"}}, nil)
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
	if len(*asked) != 1 || (*asked)[0] != "marvel-regws" {
		t.Errorf("listed %v, want marvel-regws once", *asked)
	}
}

// A listing that failed says nothing about the pane: not there and not gone.
func TestRegisterPaneAliveAfterAFailedListingIsNotAReading(t *testing.T) {
	for name, err := range map[string]error{
		"an error":  errors.New("list-panes: exit status 1"),
		"a timeout": tmux.ErrTmuxTimeout,
	} {
		t.Run(name, func(t *testing.T) {
			d, asked := paneFixture(t, map[string]string{seatWorker0: "%1", seatWorker1: "%2"}, nil, err)
			rows, _ := getRegister(t, d)
			for _, seat := range []string{seatWorker0, seatWorker1} {
				wantCell(t, seat+" pane.alive", rowFor(t, rows, seat).PaneAlive, "", time.Time{}, time.Time{}, "tmux-unread")
			}
			if len(*asked) != 1 {
				t.Errorf("listed %d times, want 1", len(*asked))
			}
		})
	}
}

// After one listing times out the rest of the read does not wait on tmux again.
func TestRegisterStopsListingPanesAfterATimeout(t *testing.T) {
	d, asked := paneFixture(t, map[string]string{seatWorker0: "%1"}, nil, tmux.ErrTmuxTimeout)
	if err := d.store.CreateSession(&api.Session{Name: "other-g1-0", Workspace: "zzws", State: api.SessionRunning, PaneID: "%3"}); err != nil {
		t.Fatal(err)
	}
	rows, _ := getRegister(t, d)
	wantCell(t, "pane.alive", rowFor(t, rows, "zzws/other-g1-0").PaneAlive, "", time.Time{}, time.Time{}, "tmux-unread")
	if len(*asked) != 1 {
		t.Errorf("listed %v, want one listing", *asked)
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

// Each tmux session is listed for its own seats, and only a pane id that is the
// seat's own counts: neither a longer nor a shorter id that shares its start.
func TestRegisterPaneAliveIsReadPerWorkspaceByExactPane(t *testing.T) {
	d, _ := paneFixture(t, map[string]string{seatWorker0: "%2", seatPlain: "%30"}, nil, nil)
	if err := d.store.CreateSession(&api.Session{Name: "other-g1-0", Workspace: "zzws", State: api.SessionRunning, PaneID: "%7"}); err != nil {
		t.Fatal(err)
	}
	d.listPanes = func(session string) ([]tmux.PaneInfo, error) {
		if session == "marvel-zzws" {
			return []tmux.PaneInfo{{ID: "%7"}}, nil
		}
		return []tmux.PaneInfo{{ID: "%20"}, {ID: "%3"}}, nil
	}
	rows, _ := getRegister(t, d)
	for seat, want := range map[string]string{seatWorker0: "pane not listed", seatPlain: "pane not listed", "zzws/other-g1-0": "pane listed"} {
		if got := rowFor(t, rows, seat).PaneAlive; got.Value != want {
			t.Errorf("%s pane.alive = %+v, want %q", seat, got, want)
		}
	}
}

// A failure that is not a timeout is one tmux session's own: the next one is
// still listed.
func TestRegisterListsTheNextWorkspaceAfterAListingError(t *testing.T) {
	d, _ := paneFixture(t, map[string]string{seatWorker0: "%1"}, nil, nil)
	if err := d.store.CreateSession(&api.Session{Name: "other-g1-0", Workspace: "zzws", State: api.SessionRunning, PaneID: "%7"}); err != nil {
		t.Fatal(err)
	}
	// Rows are read in no fixed order, so the listing that fails is whichever
	// is asked first.
	seats := map[string]string{"marvel-regws": seatWorker0, "marvel-zzws": "zzws/other-g1-0"}
	var asked []string
	d.listPanes = func(session string) ([]tmux.PaneInfo, error) {
		asked = append(asked, session)
		if len(asked) == 1 {
			return nil, errors.New("list-panes: exit status 1")
		}
		return []tmux.PaneInfo{{ID: "%1"}, {ID: "%7"}}, nil
	}
	rows, _ := getRegister(t, d)
	if len(asked) != 2 {
		t.Fatalf("listed %v, want both workspaces", asked)
	}
	wantCell(t, "pane.alive", rowFor(t, rows, seats[asked[0]]).PaneAlive, "", time.Time{}, time.Time{}, "tmux-unread")
	if got := rowFor(t, rows, seats[asked[1]]).PaneAlive; got.Value != "pane listed" {
		t.Errorf("the second workspace's pane.alive = %+v, want pane listed", got)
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
