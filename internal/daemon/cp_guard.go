package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/events"
)

// The cp guard decides, before anything touches a jail, whether one file.put or
// file.get call may go on. It holds the order of the design's checks: the owner's
// policy (A1, A2, A6), the E1 gate (A8), the request bound (I5), the workspace,
// the key's scope and the caller the policy names (A3, A4), then the string
// rules (C1 to C3, C11, K1). Every refusal writes its audit line and emits an
// event. file.put calls it through cpService (P4); P5 adds file.get. Until P6
// only an admin key or the local socket can reach them, and only where a policy
// enables them.

// cpCall is what the guard needs to know about one file.put or file.get call.
type cpCall struct {
	Method    string
	Workspace string
	Path      string
	Declared  int64
	// Bytes is what the call carries when that is known before the call, as a
	// put's body is. The daily budget charges the larger of Declared and Bytes.
	Bytes  int64
	Caller caller

	// wsNamed is set by Admit once the policy is read: the policy names the
	// workspace. An event carries the workspace only then.
	wsNamed bool
}

// cpAdmission is what an admitted call may go on to use.
type cpAdmission struct {
	Workspace   string
	Direction   string
	Jail        string
	RefuseRoots []string
	DailyBytes  int64
}

// cpEnv holds the guard's seams to the host, so a test can say who owns a file,
// what the kernel lets the daemon write, and whether an E1 profile exists,
// without privileges.
type cpEnv struct {
	// UID is the daemon's effective user id.
	UID func() int
	// OwnerOf is the owner of a file read from its FileInfo.
	OwnerOf func(fi os.FileInfo) int
	// Writable asks the kernel whether the daemon can write path. It is
	// faccessat with W_OK and AT_EACCESS, which counts every group the daemon
	// is in and any ACL; mode bits alone do not.
	Writable func(path string) (bool, error)
	// E1 reports whether sessions run under an E1 profile that denies reads of
	// every cp jail (A8). E1 is not built, so the default is false.
	E1 func() bool
	// Bound is the daemon's request bound (I5).
	Bound func() int64
	Now   func() time.Time
	// Roots lists the directories of marvel's own that no jail may be, hold or
	// sit inside (C12).
	Roots func() []cpRoot
	// Hook is called between a check and the use of its result, so a test can
	// swap a file there. It is nil outside tests.
	Hook func(stage string)
}

func defaultCPEnv() cpEnv {
	return cpEnv{
		UID: os.Geteuid,
		OwnerOf: func(fi os.FileInfo) int {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				return int(st.Uid)
			}
			return -1
		},
		Writable: func(path string) (bool, error) {
			return cpWriteAccess(unix.Faccessat(unix.AT_FDCWD, path, unix.W_OK, unix.AT_EACCESS))
		},
		E1:    func() bool { return false },
		Bound: func() int64 { return maxRequestBytes },
		Now:   time.Now,
	}
}

type cpGuard struct {
	policyPath string
	env        cpEnv
	audit      *cpAudit
	logf       func(format string, args ...any)
	emit       events.Emitter

	mu   sync.Mutex
	last string
	seen bool
}

// newCPGuard builds a guard. A nil seam takes its default.
func newCPGuard(policyPath string, env cpEnv, audit *cpAudit, logf func(format string, args ...any), em events.Emitter) *cpGuard {
	d := defaultCPEnv()
	if env.UID == nil {
		env.UID = d.UID
	}
	if env.OwnerOf == nil {
		env.OwnerOf = d.OwnerOf
	}
	if env.Writable == nil {
		env.Writable = d.Writable
	}
	if env.E1 == nil {
		env.E1 = d.E1
	}
	if env.Bound == nil {
		env.Bound = d.Bound
	}
	if env.Now == nil {
		env.Now = d.Now
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &cpGuard{policyPath: policyPath, env: env, audit: audit, logf: logf, emit: em}
}

// cpDirection is "put" or "get" for the two cp methods and "" for any other.
func cpDirection(method string) string {
	switch method {
	case "file.put":
		return "put"
	case "file.get":
		return "get"
	}
	return ""
}

func cpCallerID(c caller) string {
	if c.local {
		return "local"
	}
	return c.fingerprint
}

// Admit runs the checks for one call and returns what the call may use, or a
// *cpRefusal. It reads the policy on every call, so removing the file or
// setting enabled = false takes effect on the next call with no restart (A6).
func (g *cpGuard) Admit(call cpCall) (*cpAdmission, error) {
	dir := cpDirection(call.Method)
	pol, perr := g.readPolicy()
	g.noteResult(perr)
	if perr != nil {
		return nil, g.refuse(call, dir, perr)
	}
	_, call.wsNamed = pol.Workspaces[call.Workspace]
	if !g.env.E1() {
		return nil, g.refuse(call, dir, cpRefuseCheck("A8", "e1", "no E1 profile denies reads of the cp jails"))
	}
	if g.env.Bound() <= 0 {
		return nil, g.refuse(call, dir, cpRefuseCheck("I5", "bound", "the request bound is not positive"))
	}
	if dir == "" {
		return nil, g.refuse(call, dir, cpRefuseCheck("A3", "method", "the method is not a cp method"))
	}
	ws, ok := pol.Workspaces[call.Workspace]
	if !ok || ws.Jail == "" {
		return nil, g.refuse(call, dir, cpRefuseCheck("A3", "workspace", "the policy names no jail for the workspace"))
	}
	if !cpHasDirection(ws.Directions, dir) {
		return nil, g.refuse(call, dir, cpRefuseCheck("A3", "direction", "the workspace does not allow this direction"))
	}
	// The scope and the policy must both allow the call: an admin or file key,
	// then the caller row below. A credential-push key never may (A4).
	if call.Caller.scope != ScopeAdmin && call.Caller.scope != ScopeFile {
		return nil, g.refuse(call, dir, cpRefuseCheck("A4", "scope", "the key's scope may not call cp"))
	}
	row, ok := cpCallerRow(ws, call.Caller, dir)
	if !ok {
		return nil, g.refuse(call, dir, cpRefuseCheck("A3", "caller", "the policy does not allow the caller in this direction"))
	}
	if err := checkCPName(call.Path); err != nil {
		return nil, g.refuse(call, dir, cpAsRefusal(err))
	}
	prefixes := row.PutPrefixes
	if dir == "get" {
		prefixes = row.GetPrefixes
	}
	if !cpInPrefixes(call.Path, prefixes) {
		return nil, g.refuse(call, dir, cpRefuseCheck("A3", "prefix", "the path is outside the caller's prefixes"))
	}
	if !g.audit.Ready() {
		return nil, g.auditLost("admit")
	}
	return &cpAdmission{
		Workspace: call.Workspace, Direction: dir, Jail: ws.Jail,
		RefuseRoots: append([]string(nil), ws.RefuseRoots...), DailyBytes: ws.DailyBytes,
	}, nil
}

// cpCallerRow finds the policy row that names the caller for this direction.
// The word "local" names the daemon's own socket and nothing else: a remote key
// whose fingerprint is spelled that way, or empty, matches no row.
func cpCallerRow(ws cpWorkspacePolicy, c caller, dir string) (cpCallerPolicy, bool) {
	id := c.fingerprint
	if c.local {
		id = "local"
	} else if id == "" || id == "local" {
		return cpCallerPolicy{}, false
	}
	for _, row := range ws.Callers {
		if row.ID == id && cpHasDirection(row.Directions, dir) {
			return row, true
		}
	}
	return cpCallerPolicy{}, false
}

// refuse writes the refusal's audit line, emits its event and returns the
// refusal. If the line cannot be written the call is refused as U1 instead, so
// nothing enters the jail on a call the audit did not see.
func (g *cpGuard) refuse(call cpCall, dir string, r *cpRefusal) error {
	line := cpAuditLine{
		Caller: cpCallerID(call.Caller), Scope: string(call.Caller.scope), Direction: dir,
		Declared: call.Declared, Outcome: "refused", Rule: r.Rule, Detail: r.Detail,
	}
	line.Path, line.PathSHA256, line.PathLen = cpBounded(call.Path, cpMaxPath)
	line.Workspace, line.WorkspaceSHA256, line.WorkspaceLen = cpBounded(call.Workspace, cpMaxComponent)
	if !g.audit.Ready() || g.audit.Append(line) != nil {
		return g.auditLost(r.Rule)
	}
	if ev := cpEventFor(line); ev.Kind != "" {
		// An event leaves the host. It names the workspace only when the owner's
		// policy does, never a name a caller chose.
		if !call.wsNamed {
			ev.Workspace = ""
		}
		events.Emit(g.emit, ev)
	}
	return r
}

// auditLost refuses a call whose line could not be written. The daemon log says
// which rule the call would have met, never a path.
func (g *cpGuard) auditLost(rule string) error {
	g.logf("cp audit: the audit file cannot be written; a call is refused (%s)", rule)
	return cpRefuseCheck("U1", "audit", "the audit file cannot be written")
}

// noteResult writes one daemon-log line when the policy result differs from the
// last call's, and always on the first call after a start (A6). The line names
// the rule and the check, never the policy's contents.
func (g *cpGuard) noteResult(r *cpRefusal) {
	res := "ok"
	if r != nil {
		res = r.Rule + " (" + r.Check + ")"
	}
	g.mu.Lock()
	changed := !g.seen || res != g.last
	g.seen, g.last = true, res
	g.mu.Unlock()
	if changed {
		g.logf("cp policy: %s", res)
	}
}

// OpenJail opens the jail an admitted call names (C4, C5, C12, C13). A refusal
// writes its audit line and event like any other. The guard refuses when no
// list of marvel's own roots is wired, since a jail checked against nothing
// would pass C12 by silence.
func (g *cpGuard) OpenJail(call cpCall, adm *cpAdmission) (*cpJail, error) {
	if g.env.Roots == nil {
		return nil, g.refuse(call, adm.Direction, cpRefuseCheck("C12", "roots", "no list of marvel's own directories is wired"))
	}
	j, err := openCPJail(adm.Jail, adm.RefuseRoots, cpJailEnv{Roots: g.env.Roots, UID: g.env.UID, OwnerOf: g.env.OwnerOf, Hook: g.env.Hook})
	if err != nil {
		return nil, g.refuse(call, adm.Direction, cpAsRefusal(err))
	}
	return j, nil
}

// cpBounded returns text unchanged when it is at most max bytes. Past that it
// returns no text, the sha256 of the text and its length.
func cpBounded(text string, max int) (kept, sum string, n int) {
	if len(text) <= max {
		return text, "", 0
	}
	h := sha256.Sum256([]byte(text))
	return "", hex.EncodeToString(h[:]), len(text)
}

// cpWriteAccess reads the result of faccessat with W_OK. Only a plain no, EACCES
// or EROFS, says the daemon cannot write the path. Any other error (EIO, ENOENT
// after a swap, ELOOP) says nothing about writability, so it comes back as an
// error and the caller refuses: an A1 check that cannot be answered does not
// pass.
func cpWriteAccess(err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EROFS):
		return false, nil
	}
	return false, err
}

// cpAsRefusal returns the refusal inside err. An error from the string rules
// that is not a refusal still refuses the call: it comes back as a C1 refusal
// with fixed text, never a panic in the request path and never err's text.
func cpAsRefusal(err error) *cpRefusal {
	var r *cpRefusal
	if errors.As(err, &r) {
		return r
	}
	return cpRefuseCheck("C1", "name", "the path could not be checked")
}
