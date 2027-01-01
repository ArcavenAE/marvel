package session

import (
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime"
)

// bootstrapRecord is the session's record of a bootstrap result.
func (m *Manager) bootstrapRecord(res runtime.BootstrapResult) *api.SessionBootstrap {
	return nil
}

// noteAdoptedBootstrap records that an adopted pane's launch is unknown, where
// the session holds no record of it.
func (m *Manager) noteAdoptedBootstrap(key string) {}
