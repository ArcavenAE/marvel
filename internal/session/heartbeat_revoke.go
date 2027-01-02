package session

import (
	"fmt"

	"github.com/arcavenae/marvel/internal/api"
)

// RevokeHeartbeatToken revokes the session's current token and leaves the
// session running. The token that replaces it is minted and discarded, so no
// holder has it: the seat reports again only after it is replaced. The session
// lock keeps a launch or a repair from writing the old token around the revoke.
func (m *Manager) RevokeHeartbeatToken(key, by string) (api.Session, error) {
	if _, err := m.store.GetSession(key); err != nil {
		return api.Session{}, err
	}
	if m.revokeRead != nil {
		m.revokeRead()
	}
	var out api.Session
	var err error
	m.withSessionLock(key, func() {
		var hash string
		if _, hash, err = api.NewHeartbeatToken(); err != nil {
			err = fmt.Errorf("session %s: %w", key, err)
			return
		}
		out, err = m.store.RevokeHeartbeatToken(key, hash, by)
	})
	return out, err
}
