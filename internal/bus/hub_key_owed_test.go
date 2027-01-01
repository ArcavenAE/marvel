package bus

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// upThroughTheOldAddress is a daemon cut off from the configured name whose
// link runs through a remembered address the approved key proved, with a
// reloader the test can change.
func upThroughTheOldAddress(t *testing.T, opts ...func(*Supervisor)) (*Supervisor, *Manager) {
	t.Helper()
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	r.remember(t, time.Now())
	opts = append(opts, func(s *Supervisor) {
		swap := &swapReloader{}
		swap.set(s.ReloadRead)
		s.mgr.Reloader = swap
	})
	s, m, _ := r.daemon(t, loopbackListen(t), r.approved, opts...)
	waitFor(t, loadedBrokerWait, "the link through the remembered address", leafIs(s, "up"))
	return s, m
}

// A change of key the broker has not taken is not success, and the same
// command tries the reload again.
func TestAHubKeyChangeTheReloadFailedIsTriedByTheSameCommand(t *testing.T) {
	// One retry by the rounds at most, so that the command is what is tested.
	s, m := upThroughTheOldAddress(t, func(s *Supervisor) { s.hubRetry = time.Hour })
	var broken atomic.Bool
	broken.Store(true)
	swapIn(m, func() (bool, error) {
		if broken.Load() {
			return false, errors.New("no signal")
		}
		return s.ReloadRead()
	})
	other := "SHA256:" + strings.Repeat("A", 43)
	if err := m.SetHubKey(other); err == nil {
		t.Error("the first set said success although the reload failed")
	}
	// Longer than several readings, so the rounds have had their try.
	time.Sleep(2 * time.Second)
	if err := m.SetHubKey(other); err == nil {
		t.Error("the same set again said success although the broker has taken nothing")
	}
	broken.Store(false)
	if err := m.SetHubKey(other); err != nil {
		t.Errorf("set with a working reload: %v", err)
	}
	waitFor(t, loadedBrokerWait, "the link through the old address to end", leafIs(s, "down"))
}

// With no answer read the command says so, and marvel asks again by itself,
// with the link up: the reload is what ends that link.
func TestAnUnsetTheBrokerDidNotAnswerIsTriedAgainWithTheLinkUp(t *testing.T) {
	s, m := upThroughTheOldAddress(t)
	var calls atomic.Int32
	swapIn(m, func() (bool, error) {
		// Several, so that one retry is not enough.
		if calls.Add(1) <= 3 {
			return false, nil
		}
		return s.ReloadRead()
	})
	if err := m.SetHubKey(""); err == nil {
		t.Error("unset said success with no answer to the reload read")
	}
	waitFor(t, loadedBrokerWait, "the link through the old address to end", leafIs(s, "down"))
}
