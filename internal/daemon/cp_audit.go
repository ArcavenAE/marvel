package daemon

import (
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/events"
)

// cpAuditLine is one line of the cp audit file (marvel-cp design, U1).
type cpAuditLine struct {
	Time      string `json:"time"`
	Daemon    string `json:"daemon"`
	Caller    string `json:"caller"`
	Scope     string `json:"scope"`
	Direction string `json:"direction"`
	Workspace string `json:"workspace"`
	Path      string `json:"path"`
	Declared  int64  `json:"declared"`
	Actual    int64  `json:"actual"`
	SHA256    string `json:"sha256,omitempty"`
	Outcome   string `json:"outcome"`
	Rule      string `json:"rule,omitempty"`
	Detail    string `json:"detail,omitempty"`
	OldSize   int64  `json:"old_size,omitempty"`
	OldSHA256 string `json:"old_sha256,omitempty"`
}

type cpAuditOptions struct {
	DaemonID     string
	Lock         sync.Locker
	Now          func() time.Time
	MaxFileBytes int64
	MaxFiles     int
}

type cpAudit struct{}

func openCPAudit(path string, opts cpAuditOptions) (*cpAudit, error) { return &cpAudit{}, nil }

func (a *cpAudit) Append(l cpAuditLine) error { return nil }

func (a *cpAudit) Placement(fn func() error) error { return fn() }

func (a *cpAudit) Close() error { return nil }

func cpEventFor(l cpAuditLine) events.Event { return events.Event{} }

func cpDaemonID(home string, start time.Time) string { return "" }
