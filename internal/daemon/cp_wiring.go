package daemon

import (
	"log"
	"os"
	"path/filepath"
	"runtime"

	"github.com/arcavenae/marvel/internal/paths"
)

// CPWiringFor is the wiring of the daemon command: the audit file under the
// daemon's log directory, marvel's own directories, and the policy path. The
// policy path is one per host and takes no flag or variable, since the daemon's
// user must not choose the file that limits it (A1). A layout with no home
// wires nothing.
func CPWiringFor(layout paths.Layout) CPWiring {
	if layout.Home == "" {
		return CPWiring{}
	}
	policy := "/etc/marvel/cp.toml"
	if runtime.GOOS == "darwin" {
		// /etc is a link on macOS, and the path must be its own real path.
		policy = "/private/etc/marvel/cp.toml"
	}
	// With no user home the store's path is relative, which C12 refuses.
	user, _ := os.UserHomeDir()
	return CPWiring{
		PolicyPath:   policy,
		AuditFile:    filepath.Join(layout.LogDir(), "cp-audit.jsonl"),
		Home:         layout.Home,
		RunDir:       layout.RunDir(),
		CompanyStore: filepath.Join(user, ".local", "share", "marvel", "companies"),
	}
}

// CPWiring is what a daemon needs to build its cp service
// (docs/design/marvel-cp.md, section 12, P8). The zero value builds none, as
// for a daemon built directly in a test.
type CPWiring struct {
	// PolicyPath is the owner's policy file (A1).
	PolicyPath string
	// AuditFile is the cp audit file (U1).
	AuditFile string
	// Home, RunDir and CompanyStore are marvel's own directories that no jail
	// may meet (C12).
	Home         string
	RunDir       string
	CompanyStore string

	// Host is nil in the marvel command. See CPHost.
	Host *CPHost

	// env replaces the guard's seams to the host, so a test can say who owns a
	// file without privileges.
	env cpEnv
}

// CPHost replaces what the policy checks ask the host (A1): the daemon's user
// id, who owns a file and whether the daemon can write a path. It is for tests,
// which cannot create a file another user owns. The marvel command never sets
// it, and no flag, variable or config key reaches it.
type CPHost struct {
	UID      func() int
	OwnerOf  func(fi os.FileInfo) int
	Writable func(path string) (bool, error)
}

// attachCP builds the cp service (P8). With no policy file it still exists, so
// a refused call writes its audit line, with the exceptions U1 names
// (docs/design/marvel-cp.md). An audit file that cannot be opened
// leaves cp unbuilt, and every call is refused (U1).
func (d *Daemon) attachCP() {
	w := d.cpWiring
	if w.AuditFile == "" {
		return
	}
	err := os.MkdirAll(filepath.Dir(w.AuditFile), 0o700)
	var audit *cpAudit
	if err == nil {
		audit, err = openCPAudit(w.AuditFile, cpAuditOptions{DaemonID: cpDaemonID(w.Home, d.startedAt)})
	}
	if err != nil {
		log.Printf("cp: not set up, every file.put and file.get is refused: %v", err)
		return
	}
	env := w.env
	if h := w.Host; h != nil {
		env.UID, env.OwnerOf, env.Writable = h.UID, h.OwnerOf, h.Writable
	}
	env.Roots = func() []cpRoot {
		var workdirs []string
		for _, s := range d.store.ListSessions() {
			if s.WorkDir != "" {
				workdirs = append(workdirs, s.WorkDir)
			}
		}
		return cpMarvelRoots(w.Home, w.RunDir, w.CompanyStore, workdirs)
	}
	d.cp = newCPService(newCPGuard(w.PolicyPath, env, audit, log.Printf, d.events), audit)
}

// auditCPEarly asks refuse for the line and event of a file.put or file.get
// refused before the cp service reads the request (U1). Its workspace and path are not
// known, and nothing the caller sent is copied into the line. Any other method,
// and a daemon with no cp service, write nothing.
func (d *Daemon) auditCPEarly(method string, c caller, r *cpRefusal) {
	dir := cpDirection(method)
	if d.cp == nil || dir == "" {
		return
	}
	// The answer is the caller's own; refuse logs a line it could not write.
	_ = d.cp.guard.refuse(cpCall{Method: method, Caller: c}, dir, r)
}

func cpBadParams() *cpRefusal {
	return cpRefuseCheck("params", "parse", "the request parameters do not parse")
}
