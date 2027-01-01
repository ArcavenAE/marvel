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
	wantCell(t, "login.state", rowFor(t, rows, seatWorker0).LoginState, "ok", now, now.Add(7*time.Hour), "login-status")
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
