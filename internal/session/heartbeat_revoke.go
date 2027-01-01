package session

import "github.com/arcavenae/marvel/internal/api"

// RevokeHeartbeatToken revokes the session's current token.
func (m *Manager) RevokeHeartbeatToken(key, by string) (api.Session, error) {
	// Not built yet.
	return m.store.GetSession(key)
}
