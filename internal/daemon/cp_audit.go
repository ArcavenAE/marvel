package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/rlog"
)

// cpAuditLine is one line of the cp audit file (docs/design/marvel-cp.md, U1).
// A placement writes an intent line before the link or rename and an outcome
// line after it, once the parent directory is synced; a refusal writes one
// line. A refused line never carries a digest: a K1 refusal's digest would
// fingerprint a secret.
type cpAuditLine struct {
	Time      string `json:"time"`
	Daemon    string `json:"daemon"`
	Caller    string `json:"caller"`
	Scope     string `json:"scope"`
	Direction string `json:"direction"`
	Workspace string `json:"workspace,omitempty"`
	Path      string `json:"path,omitempty"`
	// A path or a workspace name past its limit (C2's 1024 bytes and 255 bytes)
	// is not written: the line carries its digest and its length, so a caller's
	// padding cannot rotate the owner's record out of the file.
	PathSHA256      string `json:"path_sha256,omitempty"`
	PathLen         int    `json:"path_len,omitempty"`
	WorkspaceSHA256 string `json:"workspace_sha256,omitempty"`
	WorkspaceLen    int    `json:"workspace_len,omitempty"`
	Declared        int64  `json:"declared"`
	Actual          int64  `json:"actual"`
	SHA256          string `json:"sha256,omitempty"`
	// Outcome is intent, written, replaced, read, or refused.
	Outcome string `json:"outcome"`
	Rule    string `json:"rule,omitempty"`
	Detail  string `json:"detail,omitempty"`
	// OldSize and OldSHA256 describe the file a replace overwrote.
	OldSize   int64  `json:"old_size,omitempty"`
	OldSHA256 string `json:"old_sha256,omitempty"`
}

// cpAuditOptions tunes the audit writer. Zero values take the defaults.
type cpAuditOptions struct {
	// DaemonID names the daemon on every line: a hash of its home and start
	// time (cpDaemonID).
	DaemonID string
	// Lock is the placement lock seam. P4 fills it with a flock on the reserved
	// directory's verified descriptor; the default is a mutex in this process.
	Lock sync.Locker
	// Now is the clock; nil means time.Now.
	Now          func() time.Time
	MaxFileBytes int64
	MaxFiles     int
}

const (
	cpAuditDefaultFileBytes = 4 << 20
	cpAuditDefaultFiles     = 4
)

// cpAudit writes the cp audit file through marvel's size-rotating writer, mode
// 0600 and O_APPEND. The file is a record, not a control: any seat runs as the
// daemon's user and can rewrite it, and rotation drops the oldest lines once
// the cap is reached.
type cpAudit struct {
	w      io.WriteCloser
	id     string
	now    func() time.Time
	lock   sync.Locker
	closed atomic.Bool

	// mu keeps torn with the write it describes. torn is set when a write
	// stopped part way through a line, so the next one starts on a new line.
	mu   sync.Mutex
	torn bool
}

func openCPAudit(path string, opts cpAuditOptions) (*cpAudit, error) {
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = cpAuditDefaultFileBytes
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = cpAuditDefaultFiles
	}
	if opts.Lock == nil {
		opts.Lock = &sync.Mutex{}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	w, err := rlog.Open(path, rlog.Options{MaxFileBytes: opts.MaxFileBytes, MaxFiles: opts.MaxFiles, Mode: 0o600})
	if err != nil {
		return nil, fmt.Errorf("open the cp audit file: %w", err)
	}
	return &cpAudit{w: w, id: opts.DaemonID, now: opts.Now, lock: opts.Lock, torn: cpEndsMidLine(path)}, nil
}

// cpEndsMidLine reports whether path holds text whose last byte is not a
// newline, as a write that stopped before a restart leaves it.
func cpEndsMidLine(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return false
	}
	last := make([]byte, 1)
	_, err = f.ReadAt(last, fi.Size()-1)
	return err == nil && last[0] != '\n'
}

// Append stamps the line with the time and the daemon and writes it as one
// write, so a line is never split by a rotation. An error means the line may
// not be on disk. Before a placement, and before a get's bytes are sent, the
// caller refuses the call (U1: the audit fails closed); after a placement it
// notes the error in the daemon log.
func (a *cpAudit) Append(l cpAuditLine) error {
	l.Time = a.now().UTC().Format(time.RFC3339)
	l.Daemon = a.id
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.torn {
		b = append([]byte{'\n'}, b...)
	}
	// A write that put nothing down leaves the file as it was.
	n, err := a.w.Write(b)
	if n > 0 {
		a.torn = b[n-1] != '\n'
	}
	return err
}

// Placement runs fn under the placement lock. P4 writes the intent line, links
// or renames the file, syncs the parent and writes the outcome line inside it
// (O4), so two placements to one jail do not interleave. Append does not take
// the lock, so fn can call it.
func (a *cpAudit) Placement(fn func() error) error {
	a.lock.Lock()
	defer a.lock.Unlock()
	return fn()
}

// Ready reports whether a line can still be written.
func (a *cpAudit) Ready() bool { return a != nil && !a.closed.Load() }

func (a *cpAudit) Close() error {
	a.closed.Store(true)
	return a.w.Close()
}

// cpEventFor is the event for one audit line. An event reaches every watcher
// and can leave the host, so it carries the sha256 and length of the path and
// never the path, and the rule but not the detail, which can name a policy key
// (U1, U2). A line with no known direction has no event.
func cpEventFor(l cpAuditLine) events.Event {
	var kind events.Kind
	switch l.Direction {
	case "put":
		kind = events.KindFilePut
	case "get":
		kind = events.KindFileGet
	default:
		return events.Event{}
	}
	// A path past its limit was not kept on the line: its digest and length were.
	digest, plen := l.PathSHA256, l.PathLen
	if digest == "" {
		sum := sha256.Sum256([]byte(l.Path))
		digest, plen = hex.EncodeToString(sum[:]), len(l.Path)
	}
	msg := fmt.Sprintf("%s %s", kind, l.Outcome)
	ev := events.Event{Kind: kind, Severity: events.SeverityInfo, Workspace: l.Workspace}
	if l.Outcome == "refused" {
		ev.Severity = events.SeverityWarning
		ev.Reason = l.Rule
		msg += " " + l.Rule
	}
	ev.Message = fmt.Sprintf("%s path_sha256=%s path_len=%d", msg, digest, plen)
	return ev
}

// cpDaemonID is a short hash of the daemon's home and start time, so two
// daemons that share an audit file can be told apart without the home path
// appearing in it.
func cpDaemonID(home string, start time.Time) string {
	sum := sha256.Sum256([]byte(home + "\x00" + start.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:8])
}
