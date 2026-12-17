package session

import (
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux"
)

const claudeConfigDirName = "CLAUDE_CONFIG_DIR"

// recordHomeSource notes where a claude seat's config home comes from: a
// declared account's override, else the role's env, else the tmux environment.
// It runs after the override is laid on the plan, so the word is right for an
// overridden seat. Only CLAUDE_CONFIG_DIR's value is read, and it is not logged.
// The record is diagnostic: the account key does not read it.
func (m *Manager) recordHomeSource(sess *api.Session, tmuxSess string) {
	if sess.Runtime.Name != "claude" {
		return
	}
	if dir, ok := m.store.AccountEnvForSeat(sess.Workspace, sess.Team, sess.Role)[claudeConfigDirName]; ok {
		_ = sess.SetHome(api.HomeFromAccount, dir)
		return
	}
	if dir, ok := sess.Runtime.Env[claudeConfigDirName]; ok {
		_ = sess.SetHome(api.HomeFromRole, dir)
		return
	}
	read := m.HomeReader
	if read == nil {
		if m.driver == nil {
			return
		}
		read = m.driver.EnvValue
	}
	switch dir, state := read(tmuxSess, claudeConfigDirName); state {
	case tmux.BearerPresent:
		_ = sess.SetHome(api.HomeFromTmux, dir)
	case tmux.BearerAbsent:
		_ = sess.SetHome(api.HomeNone, "")
	default:
		_ = sess.SetHome(api.HomeUnknown, "")
	}
}
