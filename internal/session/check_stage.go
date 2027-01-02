package session

import (
	"errors"

	"github.com/arcavenae/marvel/internal/api"
)

// errStillChecking marks the refusal of a start whose check has not answered.
var errStillChecking = errors.New(libraryChecking)

// CheckRefusal is a start refused because a check of the role said no. It is a
// placement refusal, and reads as one.
type CheckRefusal struct{ Why string }

func (e *CheckRefusal) Error() string { return e.Why + ": " + ErrPlacementRefused.Error() }

func (e *CheckRefusal) Unwrap() error { return ErrPlacementRefused }

// Stopped reports a check ended because marvel is stopping, which says nothing
// about the role.
func (e *CheckRefusal) Stopped() bool { return e.Why == preflightStopped }

// CheckStart asks for the verdict on sess's role and uses up no pass, so that a
// start that follows still checks. pending means no answer yet, which includes
// a check that a stop ended; refused means the role cannot start, and
// StandingRefusal says why. The wait is bounded by the check's own limits.
func (m *Manager) CheckStart(sess *api.Session) (refused, pending bool) {
	_, err := m.libraryPassFor(sess, true)
	var no *CheckRefusal
	switch {
	case err == nil:
		return false, false
	case errors.Is(err, errStillChecking):
		return false, true
	case errors.As(err, &no):
		return !no.Stopped(), no.Stopped()
	}
	// No check fails another way today. One that did would say why here
	// rather than pass in silence.
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	if m.standing == nil {
		m.standing = map[string]string{}
	}
	m.standing[sess.Workspace+"/"+sess.Team+"/"+sess.Role] = err.Error()
	return true, false
}

// StandingRefusal is why a check last refused the role, until the role starts
// again or its hold is released.
func (m *Manager) StandingRefusal(roleKey string) (string, bool) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	why, ok := m.standing[roleKey]
	return why, ok
}

// RefusalStands reports that a start of sess would be refused on what is
// already on record: a hold for what the role reads now, or a refusal whose
// pause before another check is not over.
func (m *Manager) RefusalStands(sess *api.Session) bool {
	roleKey := sess.Workspace + "/" + sess.Team + "/" + sess.Role
	_, inputs, ok, err := m.libraryRequestFor(sess)
	if err != nil || !ok {
		return false
	}
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	if hold, held := m.store.LibraryHold(roleKey); held {
		return hold.Inputs == inputsHash(inputs)
	}
	c := m.libraryChecks[roleKey]
	return c != nil && c.inputs == inputs && !c.running && c.verdict != "" && m.now().Sub(c.at) < c.pause
}

// endStanding forgets the role's refusal.
func (m *Manager) endStanding(roleKey string) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	delete(m.standing, roleKey)
}
