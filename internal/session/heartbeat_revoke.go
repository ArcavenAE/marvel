package session

import (
	"fmt"

	"github.com/arcavenae/marvel/internal/api"
)

// RevokeHeartbeatToken revokes the session's current token and leaves the
// session running. The token that replaces it is minted and discarded, so no
// holder has it: the seat reports again only after it is replaced. The revoke
// applies to the launch read at the start, which the store compares in the step
// that changes the record. The session lock orders it with a repair of that
// launch's files.
func (m *Manager) RevokeHeartbeatToken(key, by string) (api.Session, error) {
	seen, err := m.store.GetSession(key)
	if err != nil {
		return api.Session{}, err
	}
	if m.revokeRead != nil {
		m.revokeRead()
	}
	var out api.Session
	m.withSessionLock(key, func() {
		var hash string
		if _, hash, err = api.NewHeartbeatToken(); err != nil {
			err = fmt.Errorf("session %s: %w", key, err)
			return
		}
		out, err = m.store.RevokeHeartbeatToken(seen, hash, by)
	})
	return out, err
}
