package daemon

import (
	"encoding/json"
	"fmt"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// handleFileGet serves file.get. It decodes the request and hands it to the cp
// service; every refusal reads `refused: <rule> (<detail>)` (U4). A daemon with
// no cp service refuses, as file.put does.
func (d *Daemon) handleFileGet(params json.RawMessage, c caller) daemonrpc.Response {
	if d.cp == nil {
		return daemonrpc.Response{Error: "refused: A2 (cp is not set up on this daemon)"}
	}
	var req api.FileGetRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}
	res, err := d.cp.Get(c, req)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	return respond(res)
}
