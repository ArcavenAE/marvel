package session

import (
	"time"

	"github.com/arcavenae/marvel/internal/config"
)

// A recipe's pre-flight check is a program a library picks the arguments for,
// run by marvel outside any session's sandbox. The host says which programs may
// run (docs/design/companies.md, "Checking a role's libraries").

// CheckHost is what a host says about pre-flight checks: the programs that may
// run and the longest limit a recipe may name. A LibraryHost that does not
// implement it allows none.
type CheckHost interface {
	Checks() ([]config.AllowedCheck, time.Duration, error)
}

// StopChecks ends every pre-flight check still running, so none outlives the
// daemon that holds its time limit.
func (m *Manager) StopChecks() { m.preflightCalled("stop") }

// ExpirePasses drops every passing check nobody used within libraryPassFresh,
// with the password file written for it. It reads the manager's clock; the
// reconcile loop calls it.
func (m *Manager) ExpirePasses() { m.preflightCalled("expire") }

func (m *Manager) preflightCalled(call string) {
	if m.PreflightHook != nil {
		m.PreflightHook(call)
	}
}
