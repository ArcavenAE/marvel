package daemon

import (
	"encoding/json"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

func (d *Daemon) handleBusHubKey(json.RawMessage) daemonrpc.Response {
	return daemonrpc.Response{Error: "bus.hubkey is not built"}
}
