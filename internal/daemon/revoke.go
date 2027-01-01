package daemon

import (
	"encoding/json"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// handleSessionRevoke revokes one session's heartbeat token.
func (d *Daemon) handleSessionRevoke(_ json.RawMessage, _ caller) daemonrpc.Response {
	// Not built yet.
	return respond(map[string]string{})
}
