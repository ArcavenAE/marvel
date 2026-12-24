package daemon

import (
	"encoding/json"
	"fmt"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// handleFilePut serves file.put. It decodes the request and hands it to the cp
// service; every refusal reads `refused: <rule> (<detail>)` (U4). A daemon with
// no cp service refuses, since no policy, audit file or list of marvel's own
// roots is wired.
func (d *Daemon) handleFilePut(params json.RawMessage, c caller) daemonrpc.Response {
	if d.cp == nil {
		return daemonrpc.Response{Error: "refused: A2 (cp is not set up on this daemon)"}
	}
	var req api.FilePutRequest
	if err := json.Unmarshal(params, &req); err != nil {
		d.auditCPEarly(daemonrpc.MethodFilePut, c, cpBadParams())
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}
	res, err := d.cp.Put(c, req)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	return respond(res)
}
