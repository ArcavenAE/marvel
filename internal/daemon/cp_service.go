package daemon

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

const (
	// cpMaxCalls is how many file.put or file.get calls run at once on one
	// daemon (I6). A third is refused as busy.
	cpMaxCalls = 2
	// cpTempMaxAge is how old a regular file in the reserved directory must be
	// before a later call removes it (O1). The hour keeps one daemon from
	// removing another daemon's live temporary file when two share a jail.
	cpTempMaxAge = time.Hour
)

// cpService runs the cp methods' calls: the guard's admission, the call slots
// (I6), the daily budget (I4) and the placement (O1, O2, O4). It holds no
// jail: every call opens its own (C4).
type cpService struct {
	guard *cpGuard
	audit *cpAudit
	// hook is called at named points of a put, so a test can stop the call or
	// hold it there. A non-nil error ends the call at that point, as a crash
	// would. Nil outside tests.
	hook func(stage string) error

	// flock takes the placement lock, waiting at most the given time. Nil means
	// cpFlock. A test sets it to make the lock fail (O4).
	flock func(d *os.File, wait time.Duration) error
	// lockWait bounds the wait for the placement lock. Zero means the default.
	lockWait time.Duration
	// replyBound is the reply bound a file.get must fit under (I3). Nil means
	// the client's own bound, daemonrpc.MaxReplyBytes. A test lowers it.
	replyBound func() int64

	slots chan struct{}

	mu        sync.Mutex
	day       string
	used      map[string]int64
	announced bool
}

func newCPService(guard *cpGuard, audit *cpAudit) *cpService {
	return &cpService{guard: guard, audit: audit, slots: make(chan struct{}, cpMaxCalls), used: map[string]int64{}}
}

func (s *cpService) at(stage string) error {
	if s.hook == nil {
		return nil
	}
	return s.hook(stage)
}

// Begin admits one call, takes a call slot (I6) and charges the workspace's
// daily budget (I4). The returned function gives the slot back and is safe to
// call more than once. A refusal is audited and emitted, like any other.
func (s *cpService) Begin(call cpCall) (*cpAdmission, func(), error) {
	adm, err := s.guard.Admit(call)
	if err != nil {
		return nil, nil, err
	}
	call.wsNamed = true
	select {
	case s.slots <- struct{}{}:
	default:
		return nil, nil, s.guard.refuse(call, adm.Direction, cpRefuseCheck("I6", "busy", "two cp calls are already running"))
	}
	var once sync.Once
	release := func() { once.Do(func() { <-s.slots }) }
	if r := s.charge(adm, call); r != nil {
		release()
		return nil, nil, s.guard.refuse(call, adm.Direction, r)
	}
	return adm, release, nil
}

// charge adds the call's bytes to the workspace's count for the UTC day, or
// refuses when they do not fit (I4). The count is in memory and per daemon, and
// the first budgeted call after a start writes one daemon-log line saying the
// counters start at zero. A put is charged for the bytes it carries, which are
// in memory when it is admitted, so a declared size the body does not match
// spends nothing it did not send. Any other call is charged for the larger of
// its declared size and the bytes it carries. A call refused here is not charged.
func (s *cpService) charge(adm *cpAdmission, call cpCall) *cpRefusal {
	if adm.DailyBytes <= 0 {
		return nil
	}
	n := max(call.Declared, call.Bytes, 0)
	if call.Method == daemonrpc.MethodFilePut {
		n = max(call.Bytes, 0)
	}
	return s.spend(adm, n, call.Method == daemonrpc.MethodFileGet)
}

// spend adds n bytes to the workspace's count for the UTC day, or refuses when
// they do not fit (I4). A get is admitted with n of zero, since the size of the
// file is not known until it is open, so with spent set the count must also be
// below the budget: a spent budget refuses a get before the file is opened.
func (s *cpService) spend(adm *cpAdmission, n int64, spent bool) *cpRefusal {
	if adm.DailyBytes <= 0 {
		return nil
	}
	today := s.guard.env.Now().UTC().Format("2006-01-02")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.announced {
		s.announced = true
		s.guard.logf("cp budget: the daily byte counters start at zero after a daemon start")
	}
	if s.day != today {
		s.day = today
		clear(s.used)
	}
	if n > adm.DailyBytes-s.used[adm.Workspace] || (spent && s.used[adm.Workspace] >= adm.DailyBytes) {
		return cpRefuseCheck("I4", "budget", "the workspace's daily byte budget is spent")
	}
	s.used[adm.Workspace] += n
	return nil
}

// Put places one file in the owner's jail (O1, O2, O4, I1). The order is the
// design's: the temporary file in the reserved directory, its digest, then under
// the placement lock the target check, the predecessor read (a replace), the
// intent line, the link or rename, the parent sync and the outcome line.
func (s *cpService) Put(c caller, req api.FilePutRequest) (api.FilePutResult, error) {
	call := cpCall{
		Method: daemonrpc.MethodFilePut, Workspace: req.Workspace, Path: req.Path,
		Declared: req.Size, Bytes: int64(len(req.Content)), Caller: c,
	}
	adm, release, err := s.Begin(call)
	if err != nil {
		return api.FilePutResult{}, err
	}
	defer release()
	call.wsNamed = true
	p := &cpPut{s: s, call: call, adm: adm, req: req}
	return p.run()
}

type cpPut struct {
	s    *cpService
	call cpCall
	adm  *cpAdmission
	req  api.FilePutRequest
}

// fail audits and returns a refusal. An error that is not a refusal comes back
// as a C1 refusal with fixed text (cpAsRefusal).
func (p *cpPut) fail(err error) (api.FilePutResult, error) {
	return api.FilePutResult{}, p.s.guard.refuse(p.call, p.adm.Direction, cpAsRefusal(err))
}

func (p *cpPut) line(outcome string) cpAuditLine {
	l := cpAuditLine{
		Caller: cpCallerID(p.call.Caller), Scope: string(p.call.Caller.scope), Direction: p.adm.Direction,
		Declared: p.call.Declared, Outcome: outcome,
	}
	l.Path, l.PathSHA256, l.PathLen = cpBounded(p.call.Path, cpMaxPath)
	l.Workspace, l.WorkspaceSHA256, l.WorkspaceLen = cpBounded(p.call.Workspace, cpMaxComponent)
	return l
}

func (p *cpPut) run() (api.FilePutResult, error) {
	if int64(len(p.req.Content)) != p.req.Size {
		return p.fail(cpRefuse("I3", "the declared size does not match the bytes"))
	}
	if !cpLowerHex64(p.req.SHA256) {
		return p.fail(cpRefuse("I1", "the digest is not a lower-case sha256"))
	}
	jail, err := p.s.guard.OpenJail(p.call, p.adm)
	if err != nil {
		return api.FilePutResult{}, err
	}
	defer func() { _ = jail.Close() }()
	if err := jail.CheckParents(p.req.Path); err != nil {
		return p.fail(err)
	}
	rd, err := jail.Reserved()
	if err != nil {
		return p.fail(err)
	}
	defer func() { _ = rd.Close() }()
	p.sweep(rd)

	tmp, sum, err := p.writeTemp(jail)
	removeTmp := func() {}
	if tmp != "" {
		// A refusal removes it too. After a placement it is already gone, and a
		// rename consumed it. It is removed once.
		removed := false
		removeTmp = func() {
			if removed {
				return
			}
			removed = true
			_ = jail.root.Remove(tmp)
			_ = p.s.at("temp-removed")
		}
		defer removeTmp()
	}
	if err != nil {
		return p.fail(err)
	}
	if err := p.s.at("temp-written"); err != nil {
		return api.FilePutResult{}, err
	}
	if sum != p.req.SHA256 {
		return p.fail(cpRefuse("I1", "the bytes do not match the digest"))
	}

	// One placement at a time per jail, on a lock of the reserved directory's
	// verified descriptor (O4): it holds across two daemons that share a jail.
	lock := p.s.flock
	if lock == nil {
		lock = cpFlock
	}
	if err := lock(rd, p.s.lockWait); err != nil {
		return p.fail(cpRefuse("O4", "the placement lock cannot be taken"))
	}
	// The temporary name goes before the lock is released, on every return, so a
	// put that waited never meets a target with two names (C10).
	defer func() {
		removeTmp()
		cpFunlock(rd)
	}()

	_, exists, err := jail.StatTarget(p.req.Path)
	if err != nil {
		return p.fail(err)
	}
	if exists && !p.req.Replace {
		return p.fail(cpRefuse("O1", "the target already exists"))
	}
	// Asked under the placement lock, so a file that appeared while the put
	// waited is covered, and before the old file is read (A3, O2). The detail
	// says nothing about that file.
	if exists && !p.adm.Replace {
		return p.fail(cpRefuseCheck("A3", "replace", "the caller may not replace a file"))
	}
	res := api.FilePutResult{Path: p.req.Path, Bytes: int64(len(p.req.Content)), SHA256: sum}
	if exists {
		size, oldSum, err := p.readPredecessor(jail)
		if err != nil {
			return p.fail(err)
		}
		res.Replaced, res.OldSize, res.OldSHA256 = true, size, oldSum
		if err := p.s.at("predecessor-read"); err != nil {
			return api.FilePutResult{}, err
		}
	}

	intent := p.outcomeLine("intent", res)
	if err := p.s.audit.Append(intent); err != nil {
		return api.FilePutResult{}, p.s.guard.auditLost("intent")
	}
	if res.Replaced {
		err = jail.root.Rename(tmp, p.req.Path)
	} else {
		err = jail.root.Link(tmp, p.req.Path)
	}
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return p.fail(cpRefuse("O1", "the target already exists"))
		}
		return p.fail(cpJailError(err, cpRefuse("C7", "a parent does not exist")))
	}
	if err := p.s.at("linked"); err != nil {
		return api.FilePutResult{}, err
	}
	if err := p.syncParent(jail); err != nil {
		return api.FilePutResult{}, errors.New("the file was placed and its directory could not be synced; the call may have landed")
	}
	outcome := "written"
	if res.Replaced {
		outcome = "replaced"
	}
	done := p.outcomeLine(outcome, res)
	if err := p.s.audit.Append(done); err != nil {
		p.s.guard.logf("cp audit: the outcome line of a placed file could not be written")
	}
	events.Emit(p.s.guard.emit, cpEventFor(done))
	// The temporary name goes while the lock is still held, so a put that waited
	// on the lock meets a target with one name and is refused as O1, not C10.
	removeTmp()
	return res, nil
}

// outcomeLine is an intent or outcome line for a call whose bytes passed the
// digest check. A replace carries the replaced file's size and sha256.
func (p *cpPut) outcomeLine(outcome string, res api.FilePutResult) cpAuditLine {
	l := p.line(outcome)
	l.Actual, l.SHA256 = res.Bytes, res.SHA256
	l.OldSize, l.OldSHA256 = res.OldSize, res.OldSHA256
	return l
}

// writeTemp writes the body to a new file in the reserved directory, mode 0600,
// created with O_EXCL through the root, syncs it and returns its name and its
// digest. The name is returned with an error too, so the caller removes it.
func (p *cpPut) writeTemp(jail *cpJail) (name, sum string, err error) {
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", "", cpRefuse("O1", "the temporary file cannot be named")
	}
	name = cpReservedDir + "/" + hex.EncodeToString(rnd[:])
	f, err := jail.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", cpRefuse("O1", "the temporary file cannot be created")
	}
	h := sha256.New()
	_, werr := io.Copy(io.MultiWriter(f, h), bytes.NewReader(p.req.Content))
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return name, "", cpRefuse("O1", "the temporary file cannot be written")
	}
	return name, hex.EncodeToString(h.Sum(nil)), nil
}

// readPredecessor reads the target's size and sha256 through the root, for a
// replace (O2, C9, C10).
func (p *cpPut) readPredecessor(jail *cpJail) (int64, string, error) {
	f, _, err := jail.OpenRead(p.req.Path)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", cpRefuse("O2", "the replaced file cannot be read")
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// syncParent makes the new name durable before the audit calls it written (O1).
func (p *cpPut) syncParent(jail *cpJail) error {
	d, err := jail.root.Open(path.Dir(p.req.Path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// sweep removes, through the reserved directory's verified descriptor, each
// regular file in it that is over an hour old (O1). A directory, a link or
// anything newer stays.
func (p *cpPut) sweep(rd *os.File) {
	names, err := rd.Readdirnames(-1)
	if err != nil {
		return
	}
	dirfd := int(rd.Fd())
	now := p.s.guard.env.Now()
	for _, n := range names {
		fd, err := unix.Openat(dirfd, n, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		f := os.NewFile(uintptr(fd), n)
		fi, err := f.Stat()
		_ = f.Close()
		if err != nil || !fi.Mode().IsRegular() || now.Sub(fi.ModTime()) <= cpTempMaxAge {
			continue
		}
		_ = unix.Unlinkat(dirfd, n, 0)
	}
}

// cpLockWait is how long a put waits for the placement lock before it is
// refused as O4. A holder that is stuck then costs the waiter its call slot for
// this long, not for ever, and the wait stays far under the hour after which a
// temporary file is swept.
const cpLockWait = 30 * time.Second

// cpLockPoll is the pause between tries for the lock.
const cpLockPoll = 10 * time.Millisecond

var errCPLockWait = errors.New("the placement lock was not free before the deadline")

// cpFlock takes an exclusive flock on the open directory, trying without
// blocking until the wait ends (cpLockWait when the wait is not set). The kernel
// releases the lock when the descriptor closes or the process exits.
func cpFlock(d *os.File, wait time.Duration) error {
	if wait <= 0 {
		wait = cpLockWait
	}
	deadline := time.Now().Add(wait)
	for {
		err := unix.Flock(int(d.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, unix.EINTR):
			continue
		case !errors.Is(err, unix.EWOULDBLOCK):
			return err
		}
		if !time.Now().Before(deadline) {
			return errCPLockWait
		}
		time.Sleep(cpLockPoll)
	}
}

func cpFunlock(d *os.File) { _ = unix.Flock(int(d.Fd()), unix.LOCK_UN) }

// cpLowerHex64 reports whether s is a sha256 in lower-case hex.
func cpLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
