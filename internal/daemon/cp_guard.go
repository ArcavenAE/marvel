package daemon

import (
	"os"
	"time"

	"github.com/arcavenae/marvel/internal/events"
)

// cpCall is what the guard needs to know about one file.put or file.get call.
type cpCall struct {
	Method    string
	Workspace string
	Path      string
	Declared  int64
	Caller    caller
}

// cpAdmission is what an admitted call may go on to use.
type cpAdmission struct {
	Workspace   string
	Direction   string
	Jail        string
	RefuseRoots []string
	DailyBytes  int64
}

// cpEnv holds the guard's seams to the host.
type cpEnv struct {
	UID      func() int
	OwnerOf  func(fi os.FileInfo) int
	Writable func(path string) bool
	E1       func() bool
	Bound    func() int64
	Now      func() time.Time
}

type cpGuard struct{}

func newCPGuard(policyPath string, env cpEnv, audit *cpAudit, logf func(format string, args ...any), em events.Emitter) *cpGuard {
	return &cpGuard{}
}

func (g *cpGuard) Admit(call cpCall) (*cpAdmission, error) { return nil, nil }

func defaultCPEnv() cpEnv { return cpEnv{} }
