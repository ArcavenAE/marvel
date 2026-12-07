package daemon

import (
	"encoding/json"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// failover.hold, failover.release and failover.clear (I-1104 FO5, design
// sections 2.1 and 5.1). Declaration-only stubs for the red tests.

func (d *Daemon) handleFailoverHold(params json.RawMessage) daemonrpc.Response {
	return daemonrpc.Response{}
}

func (d *Daemon) handleFailoverRelease(params json.RawMessage) daemonrpc.Response {
	return daemonrpc.Response{}
}

func (d *Daemon) handleFailoverClear(params json.RawMessage) daemonrpc.Response {
	return daemonrpc.Response{}
}
