package bus

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// reloaderFunc stands in for the supervisor as the manager's reloader.
type reloaderFunc func() (bool, error)

func (f reloaderFunc) Reload() error {
	_, err := f()
	return err
}

func (f reloaderFunc) ReloadRead() (bool, error) { return f() }

// swapReloader is a reloader a test can change while the daemon runs: the
// manager's own field is set before the start and left alone.
type swapReloader struct{ f atomic.Pointer[reloaderFunc] }

func (r *swapReloader) set(f reloaderFunc) { r.f.Store(&f) }

func (r *swapReloader) Reload() error { return (*r.f.Load()).Reload() }

func (r *swapReloader) ReloadRead() (bool, error) { return (*r.f.Load())() }

// swapIn puts f in the place of the daemon's reloader.
func swapIn(m *Manager, f reloaderFunc) { m.Reloader.(*swapReloader).set(f) }

// switchTeams lists two teams of one name while broken, which no render takes.
type switchTeams struct{ broken atomic.Bool }

func (s *switchTeams) ListTeams() []api.Team {
	if s.broken.Load() {
		return []api.Team{{Name: "ops", Workspace: "one"}, {Name: "ops", Workspace: "two"}}
	}
	return nil
}

// cutOffRig is a daemon whose link is up through the configured address, with
// the other address remembered, ready for the configured one to be cut.
func cutOffRig(t *testing.T) (*forwarder, *Supervisor, *Manager, *events.Ring) {
	t.Helper()
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	f := r.forward(t)
	s, m, ring := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
		swap := &swapReloader{}
		swap.set(s.ReloadRead)
		s.mgr.Reloader = swap
	})
	waitFor(t, loadedBrokerWait, "the link through the configured address", leafIs(s, "up"))
	waitFor(t, loadedBrokerWait, "the other address to be remembered", func() bool { return len(r.remembered(t).Addrs) == 1 })
	return f, s, m, ring
}

// comesBack waits for the report and then the link, and checks the new address was reported once,
// after a warning that said it had not been taken.
func comesBack(t *testing.T, s *Supervisor, ring *events.Ring) {
	t.Helper()
	// The report first: right after a cut the leaf can still read up.
	waitFor(t, loadedBrokerWait, "the report", func() bool { return len(messages(ring, events.KindBusHubAddressUsed)) > 0 })
	waitFor(t, loadedBrokerWait, "the link to return", leafIs(s, "up"))
	time.Sleep(time.Second)
	if got := messages(ring, events.KindBusHubAddressUsed); len(got) != 1 {
		t.Errorf("bus.hub-address.used = %q, want one", got)
	}
	warned := false
	for _, e := range ring.Snapshot(events.Filter{}, 0) {
		warned = warned || e.Kind == events.KindBusHubAddressNotTaken && e.Severity == events.SeverityWarning
	}
	if !warned {
		t.Error("no warning event said the list was not taken")
	}
}

// A reload that fails, or that the broker does not answer, is tried again,
// although the conf already holds the new list.
func TestAHubListTheBrokerDidNotTakeIsTriedAgain(t *testing.T) {
	for name, first := range map[string]func() (bool, error){
		"the reload fails":         func() (bool, error) { return false, errors.New("no signal") },
		"the reload is refused":    func() (bool, error) { return false, ErrReloadRefused },
		"the reload has no answer": func() (bool, error) { return false, nil },
	} {
		t.Run(name, func(t *testing.T) {
			f, s, m, ring := cutOffRig(t)
			var calls atomic.Int32
			swapIn(m, func() (bool, error) {
				if calls.Add(1) == 1 {
					return first()
				}
				return s.ReloadRead()
			})
			f.cut()
			comesBack(t, s, ring)
			if n := calls.Load(); n != 2 {
				t.Errorf("%d reloads, want the failed one and one more", n)
			}
		})
	}
}

func TestARenderThatFailsIsTriedAgain(t *testing.T) {
	f, s, m, ring := cutOffRig(t)
	teams := &switchTeams{}
	teams.broken.Store(true)
	m.mu.Lock()
	m.teams = teams
	m.mu.Unlock()
	f.cut()
	waitFor(t, loadedBrokerWait, "the warning", func() bool { return len(messages(ring, events.KindBusHubAddressNotTaken)) > 0 })
	if n := len(messages(ring, events.KindBusHubAddressUsed)); n != 0 {
		t.Errorf("reported as used %d times with no render", n)
	}
	teams.broken.Store(false)
	comesBack(t, s, ring)
}

// A list the broker has taken is not reloaded again while the link stays down.
func TestATakenHubListIsNotReloadedAgain(t *testing.T) {
	f, s, m, _ := cutOffRig(t)
	var calls atomic.Int32
	swapIn(m, func() (bool, error) { calls.Add(1); return true, nil })
	f.cut()
	waitFor(t, loadedBrokerWait, "the reload", func() bool { return calls.Load() > 0 })
	time.Sleep(3 * time.Second)
	if n := calls.Load(); n != 1 || s.Status().Leaf != "down" {
		t.Errorf("%d reloads with the leaf %s, want one and down", n, s.Status().Leaf)
	}
}

// With no answer ever read, the link coming up through the new address is what
// shows the list was taken, and it is still reported once.
func TestAnAddressTheLinkCameUpThroughIsReportedWithNoAnswerRead(t *testing.T) {
	f, s, m, ring := cutOffRig(t)
	swapIn(m, func() (bool, error) { _, err := s.ReloadRead(); return false, err })
	f.cut()
	waitFor(t, loadedBrokerWait, "the report", func() bool { return len(messages(ring, events.KindBusHubAddressUsed)) > 0 })
	waitFor(t, loadedBrokerWait, "the link to return", leafIs(s, "up"))
	time.Sleep(time.Second)
	if got := messages(ring, events.KindBusHubAddressUsed); len(got) != 1 {
		t.Errorf("bus.hub-address.used = %q, want one", got)
	}
}
