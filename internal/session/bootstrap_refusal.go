package session

import (
	"fmt"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
)

// RefusalBootstrap is the standing reason of a launch an adapter's bootstrap
// refused.
const RefusalBootstrap = "bootstrap refused"

const bootstrapRefusalSuffix = "#bootstrap"

// refuseBootstrap records and returns the refusal of a spawn. There is no
// fallback to the raw command, and the next pass tries again.
func (m *Manager) refuseBootstrap(sess *api.Session, refused *runtime.BootstrapRefusal) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + bootstrapRefusalSuffix
	msg := fmt.Sprintf("not started: %s/%s: %v", sess.Team, sess.Role, refused)
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	m.noteRefusal(sess, key, RefusalBootstrap, events.KindSessionPlacementRefused, "", msg)
	return fmt.Errorf("refuse to start session %s: %w: %w", sess.Key(), refused, ErrPlacementRefused)
}

// clearBootstrapRefusal drops the standing refusal once a bootstrap passes.
func (m *Manager) clearBootstrapRefusal(sess *api.Session) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	delete(m.refused, sess.Workspace+"/"+sess.Team+"/"+sess.Role+bootstrapRefusalSuffix)
}
