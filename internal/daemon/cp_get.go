package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// cpReplyMargin is what the reply carries beyond the file's base64 and the
// result's own fields: the response envelope, which stamps the daemon's home
// path on every reply. It is a fixed allowance, larger than any envelope seen,
// so a file that passes the size check is never a reply the client refuses.
const cpReplyMargin = 4096

// cpReplyFits reports whether a file of size bytes, base64-encoded with the
// reply envelope, fits under bound (I3). The result's own fields are measured by
// encoding the result without its content.
func cpReplyFits(size int64, path string, bound int64) bool {
	head, err := json.Marshal(api.FileGetResult{Path: path, Bytes: size, SHA256: cpZeroDigest})
	if err != nil {
		return false
	}
	// base64 is four bytes for each started three.
	encoded := (size + 2) / 3 * 4
	return encoded+int64(len(head))+cpReplyMargin <= bound
}

const cpZeroDigest = "0000000000000000000000000000000000000000000000000000000000000000"

// handleFileGet serves file.get. It decodes the request and hands it to the cp
// service; every refusal reads `refused: <rule> (<detail>)` (U4). A daemon with
// no cp service refuses, as file.put does.
func (d *Daemon) handleFileGet(params json.RawMessage, c caller) daemonrpc.Response {
	if d.cp == nil {
		return daemonrpc.Response{Error: "refused: A2 (cp is not set up on this daemon)"}
	}
	var req api.FileGetRequest
	if err := json.Unmarshal(params, &req); err != nil {
		d.auditCPEarly(daemonrpc.MethodFileGet, c, cpBadParams())
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}
	res, err := d.cp.Get(c, req)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	return respond(res)
}

// Get reads one regular file from the owner's jail (I2, I3, C8, C10). The
// guard's admission, a call slot and the budget come first, as for a put. The
// file is opened by jail.OpenRead, which holds C6, C8 and C10, and its size is
// checked against the reply bound before a byte is read.
func (s *cpService) Get(c caller, req api.FileGetRequest) (api.FileGetResult, error) {
	call := cpCall{Method: daemonrpc.MethodFileGet, Workspace: req.Workspace, Path: req.Path, Caller: c}
	adm, release, err := s.Begin(call)
	if err != nil {
		return api.FileGetResult{}, err
	}
	defer release()
	call.wsNamed = true
	g := &cpGet{s: s, call: call, adm: adm, req: req}
	return g.run()
}

type cpGet struct {
	s    *cpService
	call cpCall
	adm  *cpAdmission
	req  api.FileGetRequest
}

func (g *cpGet) fail(err error) (api.FileGetResult, error) {
	return api.FileGetResult{}, g.s.guard.refuse(g.call, g.adm.Direction, cpAsRefusal(err))
}

func (g *cpGet) bound() int64 {
	if g.s.replyBound != nil {
		return g.s.replyBound()
	}
	return daemonrpc.MaxReplyBytes()
}

func (g *cpGet) run() (api.FileGetResult, error) {
	jail, err := g.s.guard.OpenJail(g.call, g.adm)
	if err != nil {
		return api.FileGetResult{}, err
	}
	defer func() { _ = jail.Close() }()
	f, fi, err := jail.OpenRead(g.req.Path)
	if err != nil {
		return g.fail(err)
	}
	defer func() { _ = f.Close() }()
	size := fi.Size()
	if !cpReplyFits(size, g.req.Path, g.bound()) {
		return g.fail(cpRefuse("I3", "the file is too large for the reply"))
	}
	if r := g.s.spend(g.adm, size, false); r != nil {
		return g.fail(r)
	}
	if err := g.s.at("read"); err != nil {
		return api.FileGetResult{}, err
	}
	// The read is capped one byte past the size the open file reported, so a
	// file that grew after the check is noticed and refused, not served short.
	body, err := io.ReadAll(io.LimitReader(f, size+1))
	if err != nil {
		return g.fail(cpRefuse("C8", "the file cannot be read"))
	}
	if int64(len(body)) != size {
		return g.fail(cpRefuse("C6", "the file changed while it was read"))
	}
	sum := sha256.Sum256(body)
	res := api.FileGetResult{Path: g.req.Path, Bytes: size, SHA256: hex.EncodeToString(sum[:]), Content: body}

	l := cpAuditLine{
		Caller: cpCallerID(g.call.Caller), Scope: string(g.call.Caller.scope), Direction: g.adm.Direction,
		Outcome: "read", Actual: res.Bytes, SHA256: res.SHA256,
	}
	l.Path, l.PathSHA256, l.PathLen = cpBounded(g.call.Path, cpMaxPath)
	l.Workspace, l.WorkspaceSHA256, l.WorkspaceLen = cpBounded(g.call.Workspace, cpMaxComponent)
	// The audit fails closed: a read whose line cannot be written is not served.
	if err := g.s.audit.Append(l); err != nil {
		return api.FileGetResult{}, g.s.guard.auditLost("read")
	}
	events.Emit(g.s.guard.emit, cpEventFor(l))
	return res, nil
}
