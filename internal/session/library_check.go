package session

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
)

// A role that names a definition must never start without the text it names.
// This file checks the role's libraries against the host's accepted list: a
// failed check refuses the role with its reason, and a passing one hands the
// checked bytes to the launch (docs/design/companies.md, "Checking a role's
// libraries").

// LibraryHost is what the host says about libraries.
type LibraryHost interface {
	company.Env
	Accepted() ([]config.AcceptedLibrary, error)
	// SpawnLog is the file a launch appends its line to, or "" for none.
	SpawnLog() (string, error)
}

// RefusalLibrary is the reason word of a refused library check.
const RefusalLibrary = "library"

const (
	libraryRefusalSuffix = "#library"
	// libraryRecheckAfter is how long a failed start that says nothing about
	// the libraries, or a run's refusal, stands before the next check.
	libraryRecheckAfter = time.Minute
	// libraryCheckLimit is the longest a check may take and still count. A
	// later answer is dropped.
	libraryCheckLimit = time.Minute
	// A failure that waiting may mend (a check out of time, a local read or
	// write) is retried after libraryRetryFirst, then after twice as long each
	// time up to libraryRetryMax, each counted from the failure's end. After
	// libraryHoldAfter of that the role is held. A count whose last failure is
	// older than twice libraryRetryMax when a check starts is over.
	libraryRetryFirst = 30 * time.Second
	libraryRetryMax   = 5 * time.Minute
	libraryHoldAfter  = time.Hour
	libraryTooSlow    = "the library check did not finish within 1m"
	// libraryStaleMax is how many out-of-date checks of one role may still be
	// running before no other is started.
	libraryStaleMax     = 3
	libraryEarlierStuck = "three earlier library checks of this role are still running; restart marvel if they do not end"

	libraryChecking = "libraries are still being checked"
	// A check still running after libraryRecheckAfter is no longer a first
	// step: it is reported, since a dead mount never answers.
	libraryStuck = "the library check has not finished after 1m; a library folder may not be answering"
	// libraryPassFresh is how old a passing check may be when the pane is
	// asked for, counted from its end. One pass starts one seat.
	libraryPassFresh = 30 * time.Second
)

// libraryCheck is the state of one role's check. One current check runs at a
// time. A person's act (reset-health, an apply, removing the role or scaling it
// to zero) puts a running one out of date: the entry is replaced, its answer is
// dropped, and another may start, up to libraryStaleMax.
type libraryCheck struct {
	inputs  string
	running bool
	verdict string
	passed  *passedCheck
	at      time.Time
	started time.Time
	// pause is how long verdict stands before the next check.
	pause time.Duration
	// firstFail and lastFail bound the current run of failures that waiting
	// may mend. firstFail is zero when there is none. retry is its last pause,
	// kept apart from pause, which other failures also set.
	firstFail, lastFail time.Time
	retry               time.Duration
	// stale is set when the check was put out of date while it ran.
	stale bool
	// limit is the time limit of a pre-flight command this check runs.
	limit time.Duration
}

// mendable marks a refusal after a passed check that waiting may mend.
type mendable struct{ error }

func (e mendable) Unwrap() error { return e.error }

// localFault reports an error of reading or writing a file here, which is not
// an answer about the library and may not happen again.
func localFault(err error) bool {
	var path *fs.PathError
	var link *os.LinkError
	var call *os.SyscallError
	return errors.As(err, &path) || errors.As(err, &link) || errors.As(err, &call)
}

// ownRuntime reports a session that runs what its role declares. A one-off
// `marvel run` names its own: what fails about that runtime never holds the
// role. A refusal of the role's libraries does, whoever asked.
func ownRuntime(run, role api.Runtime) bool {
	or := func(v string) string { return cmp.Or(v, "claude") }
	return or(run.Name) == or(role.Name) && or(run.Command) == or(role.Command) &&
		slices.Equal(run.Args, role.Args) && run.Backend == role.Backend
}

// refusePass refuses a start that had passed its check. Unless waiting may mend
// it, it holds the role first, so that the one report names the command that
// releases it.
func (m *Manager) refusePass(sess *api.Session, pass *passedCheck, why string, mend bool) error {
	if mend {
		return mendable{m.refuseLibrary(sess, why)}
	}
	// An apply since the check makes the pass out of date as a reset does.
	_, inputs, ok, err := m.libraryRequestFor(sess)
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	if err != nil || !ok || inputs != pass.inputs {
		return m.refuseLibrary(sess, why)
	}
	return m.refusePassLocked(sess, pass, why)
}

// refusePassLocked is refusePass for a lasting refusal, under libraryMu. A pass
// put out of date since it was handed out is refused and leaves no hold.
func (m *Manager) refusePassLocked(sess *api.Session, pass *passedCheck, why string) error {
	if m.passCurrent(sess, pass) && !isRun(pass.role) && !pass.otherRuntime {
		why = m.holdLibrary(sess.Workspace+"/"+sess.Team+"/"+sess.Role, pass.inputs, why)
	}
	return m.refuseLibrary(sess, why)
}

// passCurrent reports that nothing has put the pass out of date since it was
// handed out. The caller holds libraryMu.
func (m *Manager) passCurrent(sess *api.Session, pass *passedCheck) bool {
	return m.libraryEpoch[sess.Workspace+"/"+sess.Team+"/"+sess.Role] == pass.mark
}

// libraryRequest is what one check reads, copied out of the store.
type libraryRequest struct {
	team   api.Team
	role   api.Role
	holder bool
	// session is the one that asked, which a pre-flight check answers for.
	session api.Session
}

// passedCheck is one passing check: the bytes a launch may start, and what
// they were checked against.
type passedCheck struct {
	inputs  string
	team    api.Team
	role    api.Role
	holder  bool
	company company.Library
	recipes company.Library
	params  map[string]string
	result  *company.Result
	// at is when the check ended.
	at time.Time
	// mark is the role's epoch when the pass was handed out.
	mark int
	// session is set for a pass that ran a pre-flight check, which answers only
	// for it, and passFile is the password file written for it.
	session  api.Session
	passFile string
	// counted is set while StopChecks still waits for this pass to be kept or
	// dropped.
	counted bool
	// otherRuntime is set for a launch that runs something else than the role.
	otherRuntime bool
}

// WithApplyLock runs an apply's store writes. It waits for every launch that is
// past its last library check, so the seat an apply then meets is a running one.
//
// Lock order: the caller of a launch may hold the controller's lock, so apply
// must not take it, and nothing between Create's read lock and its release may
// apply or take that lock again.
func (m *Manager) WithApplyLock(apply func() error) error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	return apply()
}

// libraryRequestFor copies what a check of the session's role reads, and the
// text that tells one set of inputs from another. ok is false for a role that
// names no definition.
func (m *Manager) libraryRequestFor(sess *api.Session) (req libraryRequest, inputs string, ok bool, err error) {
	team, gerr := m.store.GetTeam(sess.Workspace + "/" + sess.Team)
	i := -1
	if gerr == nil {
		i = slices.IndexFunc(team.Roles, func(r api.Role) bool { return r.Name == sess.Role })
	}
	// A launch asked for a definition must not go on without the text when an
	// apply has since removed it, or its role.
	if sess.Definition != "" && (i < 0 || team.Roles[i].Definition == "") {
		return req, "", false, m.refuseLibrary(sess, "the role or its definition was removed after this launch was asked for")
	}
	if i < 0 || team.Roles[i].Definition == "" {
		return req, "", false, nil
	}
	req = libraryRequest{team: team, role: team.Roles[i]}
	req.session = api.Session{Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Name: sess.Name, Predecessor: sess.Predecessor}
	req.holder = m.Bus != nil && m.Bus.GlobalRole(req.role) != ""
	// The check runs beside the store, so it gets maps of its own.
	req.role.Params = maps.Clone(req.role.Params)
	req.role.Runtime.Env = maps.Clone(req.role.Runtime.Env)
	// %#v tells the string "true" from the boolean, and prints maps in key
	// order.
	run := req.role.Runtime
	var placement api.Placement
	if ws, werr := m.store.GetWorkspace(sess.Workspace); werr == nil {
		placement = ws.Placement
	}
	inputs = fmt.Sprintf("%q %q %q %q %v %#v %#v %v %q %q %q %q %q %v", team.Company, team.Recipes, req.role.Definition,
		req.role.Recipe, req.role.AllowProposal, req.role.Params, run.Env, req.holder, run.Name, run.Command, run.Args, run.Backend,
		placement, isRun(req.role))
	// A role held by a marvel that ran no pre-flight is checked again.
	if req.role.Recipe != "" {
		inputs += " checks-v1"
	}
	return req, inputs, true, nil
}

// checkLibraries answers for the spawn of a role that names a definition: the
// passed check to start from, or a refusal. It is nil with no error for any
// other role. It never reads a library itself: the caller holds the
// controller's lock, so the read runs in the background and a later pass takes
// its answer.
func (m *Manager) checkLibraries(sess *api.Session) (*passedCheck, error) {
	return m.libraryPass(sess)
}

func (m *Manager) libraryPass(sess *api.Session) (*passedCheck, error) {
	return m.libraryPassFor(sess, false)
}

// libraryPassFor is libraryPass; with peek a fresh pass is left where it is and
// nil is returned for it.
func (m *Manager) libraryPassFor(sess *api.Session, peek bool) (*passedCheck, error) {
	roleKey := sess.Workspace + "/" + sess.Team + "/" + sess.Role
	req, inputs, ok, err := m.libraryRequestFor(sess)
	if err != nil {
		return nil, err
	}
	if !ok {
		m.clearLibraryRefusal(roleKey)
		return nil, nil
	}

	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	if hold, held := m.store.LibraryHold(roleKey); held {
		if hold.Inputs == inputsHash(inputs) && !isRun(req.role) {
			return nil, m.refuseLibrary(sess, hold.Reason)
		}
		// An apply changed what the check read, or made the role a run. A
		// delete that fails leaves a row that no longer matches.
		if err := m.store.DeleteLibraryHold(roleKey); err != nil {
			log.Printf("session: %v", err)
		}
		m.endStanding(roleKey)
	}
	if c := m.libraryChecks[roleKey]; c != nil && c.inputs != inputs {
		m.abandonCheck(roleKey)
	}
	c := m.libraryChecks[roleKey]
	if c == nil {
		if m.libraryChecks == nil {
			m.libraryChecks = map[string]*libraryCheck{}
		}
		c = &libraryCheck{inputs: inputs}
		m.libraryChecks[roleKey] = c
	}
	if !c.running {
		age := m.now().Sub(c.at)
		pass := c.passed
		if peek && pass != nil && m.now().Sub(pass.at) < libraryPassFresh {
			return nil, nil
		}
		// A pass that ran a pre-flight check answers for its own session, and
		// waits for it while it is fresh.
		if pass != nil && pass.session.Name != "" && pass.session.Name != sess.Name && m.now().Sub(pass.at) < libraryPassFresh {
			return nil, fmt.Errorf("refuse to start session %s: %w: %w", sess.Key(), errStillChecking, ErrPlacementRefused)
		}
		if pass != nil && pass.session.Name != "" && pass.session.Name != sess.Name {
			m.dropPass(pass)
			c.passed, pass = nil, nil
		}
		if pass != nil {
			c.passed = nil
			pass.mark = m.libraryEpoch[roleKey]
			if m.now().Sub(pass.at) < libraryPassFresh {
				why, mend := m.stillAccepted(pass)
				switch {
				case why == "":
					// A stop waits for the launch from here, under the hold
					// of libraryMu that took the pass, until the file is the
					// seat's or is gone. One that began earlier has cleared
					// c.passed. Create owes the Done.
					if pass.passFile != "" {
						m.checksRunning.Add(1)
					}
					return pass, nil
				case !mend:
					m.dropPass(pass)
					c.verdict, c.at, c.pause = why, m.now(), libraryRecheckAfter
					return nil, m.refusePassLocked(sess, pass, why)
				}
				m.dropPass(pass)
				c.verdict, c.at = why, m.now()
				if isRun(req.role) {
					c.pause = libraryRecheckAfter
				} else {
					m.countFailure(roleKey, c, inputs, why)
				}
				return nil, m.refuseLibrary(sess, why)
			}
			m.dropPass(pass)
		} else if c.verdict != "" && age < c.pause {
			return nil, m.refuseLibrary(sess, c.verdict)
		}
		if m.libraryStale[roleKey] >= libraryStaleMax {
			return nil, m.refuseLibrary(sess, libraryEarlierStuck)
		}
		if !c.firstFail.IsZero() && m.now().Sub(c.lastFail) > 2*libraryRetryMax {
			c.firstFail, c.pause = time.Time{}, 0
		}
		c.running, c.verdict, c.passed, c.started, c.limit = true, "", nil, m.now(), 0
		go m.runLibraryCheck(c, req, inputs)
	}
	if now := m.now(); now.Sub(c.started) > libraryCheckLimit+c.limit {
		// The time is measured here, apart from the check, which may never end.
		since := c.firstFail
		if since.IsZero() {
			since = c.started.Add(libraryCheckLimit)
		}
		if !isRun(req.role) && now.Sub(since) >= libraryHoldAfter {
			why := m.holdLibrary(roleKey, inputs, withCheckLimit(libraryTooSlow, c.limit))
			m.abandonCheck(roleKey)
			return nil, m.refuseLibrary(sess, why)
		}
		return nil, m.refuseLibrary(sess, withCheckLimit(libraryStuck, c.limit))
	}
	// The normal first step: no standing record and no event.
	return nil, fmt.Errorf("refuse to start session %s: %w: %w", sess.Key(), errStillChecking, ErrPlacementRefused)
}

// abandonCheck drops a role's check. One still running is counted until it
// returns, and what it says is ignored. The caller holds libraryMu.
func (m *Manager) abandonCheck(roleKey string) {
	if c := m.libraryChecks[roleKey]; c != nil && c.running {
		c.stale = true
		if m.libraryStale == nil {
			m.libraryStale = map[string]int{}
		}
		m.libraryStale[roleKey]++
	}
	if c := m.libraryChecks[roleKey]; c != nil {
		m.dropPass(c.passed)
		c.passed = nil
	}
	delete(m.libraryChecks, roleKey)
	// A pass already handed out is out of date too.
	if m.libraryEpoch == nil {
		m.libraryEpoch = map[string]int{}
	}
	m.libraryEpoch[roleKey]++
}

// countFailure adds one failure that waiting may mend, and holds the role when
// they have gone on for libraryHoldAfter. The caller holds libraryMu.
func (m *Manager) countFailure(roleKey string, c *libraryCheck, inputs, why string) {
	now := m.now()
	if c.firstFail.IsZero() {
		c.firstFail, c.retry = now, libraryRetryFirst
	} else {
		c.retry = min(2*c.retry, libraryRetryMax)
	}
	c.pause = c.retry
	c.lastFail = now
	if now.Sub(c.firstFail) >= libraryHoldAfter {
		m.holdLibrary(roleKey, inputs, why)
	}
}

// launchedFromPass ends a role's run of failures: a seat was started.
func (m *Manager) launchedFromPass(sess *api.Session, pass *passedCheck) {
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	if c := m.libraryChecks[sess.Workspace+"/"+sess.Team+"/"+sess.Role]; c != nil && m.passCurrent(sess, pass) {
		c.firstFail, c.pause = time.Time{}, 0
	}
}

// stillAccepted says why a passed check may no longer be used: the accepted
// list, read again, has to name the same trees. mend is set when the list could
// not be read.
func (m *Manager) stillAccepted(pass *passedCheck) (why string, mend bool) {
	accepted, err := m.Libraries.Accepted()
	if err != nil {
		return fmt.Sprintf("read the accepted list: %v", err), true
	}
	if why := unlisted(accepted, pass.company.Ident, pass.result.CompanyHash); why != "" {
		return why, false
	}
	if pass.recipes.Name != "" {
		return unlisted(accepted, pass.recipes.Ident, pass.result.RecipesHash), false
	}
	return "", false
}

// confirmLibraries is the last look before the pane: the role must still be the
// one that was checked, and its libraries still accepted.
func (m *Manager) confirmLibraries(sess *api.Session, pass *passedCheck) error {
	_, inputs, ok, err := m.libraryRequestFor(sess)
	switch {
	case err != nil:
		return err
	case pass == nil && !ok:
		return nil
	case pass == nil || !ok || inputs != pass.inputs:
		return fmt.Errorf("refuse to start session %s: the role changed while it was being started: %w", sess.Key(), ErrPlacementRefused)
	}
	if why, mend := m.stillAccepted(pass); why != "" {
		// About the role's libraries, so a one-off's refusal counts too.
		libraries := *pass
		libraries.otherRuntime = false
		return m.refusePass(sess, &libraries, why, mend)
	}
	return nil
}

func (m *Manager) runLibraryCheck(c *libraryCheck, req libraryRequest, inputs string) {
	var verdict string
	var mend bool
	var pass *passedCheck
	func() {
		// This goroutine has no caller, so a panic here would end the daemon.
		defer func() {
			if p := recover(); p != nil {
				// The panic's own text can carry anything, so it goes
				// nowhere. The stack shows arguments as words, not text.
				verdict = "the library check failed: it panicked; the daemon log has the stack"
				log.Printf("session: a library check of %s/%s panicked\n%s", req.team.Key(), req.role.Name, debug.Stack())
			}
		}()
		pass, verdict, mend = m.libraryVerdict(c, req)
		if pass != nil {
			pass.inputs = inputs
		}
	}()
	// A stop waits until the pass and its file are kept or dropped, below.
	if pass != nil && pass.counted {
		defer m.checksRunning.Done()
	}
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	roleKey := req.team.Key() + "/" + req.role.Name
	if c.stale {
		m.dropPass(pass)
		m.libraryStale[roleKey]--
		return
	}
	now := m.now()
	if verdict == preflightStopped || (m.checksStopped && pass != nil) {
		// A stop is no answer about the role: nothing is held or counted.
		m.dropPass(pass)
		c.running, c.verdict, c.passed, c.at, c.pause = false, preflightStopped, nil, now, libraryRecheckAfter
		return
	}
	if !c.started.IsZero() && now.Sub(c.started) > libraryCheckLimit+c.limit {
		m.dropPass(pass)
		pass, verdict, mend = nil, withCheckLimit(libraryTooSlow, c.limit), true
	}
	c.running, c.verdict, c.passed, c.at = false, verdict, pass, now
	if pass != nil {
		pass.at = c.at
	}
	// A check that ends after its role is gone leaves nothing behind.
	team, err := m.store.GetTeam(req.team.Key())
	if err != nil || !slices.ContainsFunc(team.Roles, func(r api.Role) bool { return r.Name == req.role.Name }) {
		m.dropPass(pass)
		delete(m.libraryChecks, roleKey)
		return
	}
	switch {
	case verdict == "":
	case isRun(req.role):
		c.pause = libraryRecheckAfter
	case mend:
		m.countFailure(roleKey, c, inputs, verdict)
	default:
		// Waiting cannot mend it.
		m.holdLibrary(roleKey, inputs, verdict)
		c.pause, c.firstFail = 0, time.Time{}
	}
}

// isRun reports a role whose seats are runs, which are never held.
func isRun(r api.Role) bool {
	return r.Schedule != nil || r.Runtime.Mode == api.RuntimeModeHeadless
}

func inputsHash(inputs string) string {
	sum := sha256.Sum256([]byte(inputs))
	return hex.EncodeToString(sum[:])
}

// holdLibrary records that the role is held for why, and returns the reason as
// stored. why names parameters and never quotes a value: a refusal that did
// would store it.
func (m *Manager) holdLibrary(roleKey, inputs, why string) string {
	at := strings.LastIndex(roleKey, "/")
	why += fmt.Sprintf("; held until `marvel reset-health %s --role %s`", roleKey[:at], roleKey[at+1:])
	// A new hold is reported once, whatever was reported before it.
	m.refusedMu.Lock()
	delete(m.holdReported, roleKey)
	m.refusedMu.Unlock()
	if err := m.store.PutLibraryHold(api.LibraryHold{Key: roleKey, Inputs: inputsHash(inputs), Reason: why}); err != nil {
		log.Printf("session: keep the library hold of %s: %v", roleKey, err)
	}
	return why
}

// withCheckLimit adds a pre-flight command's limit to a text that names the
// one minute a check has without one.
func withCheckLimit(text string, extra time.Duration) string {
	if extra == 0 {
		return text
	}
	return strings.Replace(text, "1m", "1m and the "+extra.String()+" of its pre-flight", 1)
}

// ReleaseLibraryHold forgets a role's hold and its retry record, and puts a
// running check out of date, so the next spawn checks the libraries again.
// released says there was something to forget. A hold that could not be deleted
// stands, and is the error.
func (m *Manager) ReleaseLibraryHold(workspace, team, role string) (released bool, err error) {
	key := workspace + "/" + team + "/" + role
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	_, released = m.store.LibraryHold(key)
	if err := m.store.DeleteLibraryHold(key); err != nil {
		return false, err
	}
	if c := m.libraryChecks[key]; c != nil {
		released = released || !c.firstFail.IsZero() || (c.running && m.now().Sub(c.started) > libraryCheckLimit+c.limit)
	}
	m.abandonCheck(key)
	m.endStanding(key)
	return released, nil
}

// LibraryRoles lists the roles, as workspace/team/role, that have a hold or a
// check record.
func (m *Manager) LibraryRoles() []string {
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	keys := slices.Collect(maps.Keys(m.libraryChecks))
	for _, h := range m.store.LibraryHolds() {
		keys = append(keys, h.Key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// LibraryHolds lists the held roles.
func (m *Manager) LibraryHolds() []api.LibraryHold { return m.store.LibraryHolds() }

// holdVerdict keeps why a start from a passed check failed as the check's
// answer for the same inputs, unless a newer check has started or ended. A
// refusal that holds the role has already recorded the hold (refusePass). A
// launch that ran something else than the role leaves nothing.
func (m *Manager) holdVerdict(sess *api.Session, pass *passedCheck, failed error) {
	why := strings.TrimPrefix(failed.Error(), "refuse to start session "+sess.Key()+": ")
	why = strings.TrimSuffix(why, ": "+ErrPlacementRefused.Error())
	if pass.otherRuntime {
		return
	}
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	c := m.libraryChecks[sess.Workspace+"/"+sess.Team+"/"+sess.Role]
	if c == nil || c.running || c.inputs != pass.inputs || !c.at.Equal(pass.at) || !m.passCurrent(sess, pass) {
		return
	}
	c.passed, c.verdict, c.at, c.pause = nil, why, m.now(), libraryRecheckAfter
	var later mendable
	if errors.As(failed, &later) && !isRun(pass.role) {
		m.countFailure(sess.Workspace+"/"+sess.Team+"/"+sess.Role, c, pass.inputs, why)
	}
}

// libraryVerdict is the passed check, or why the role is not started. mend is
// set when waiting may change the answer.
func (m *Manager) libraryVerdict(c *libraryCheck, req libraryRequest) (_ *passedCheck, why string, mend bool) {
	host, team, role := m.Libraries, req.team, req.role
	if host == nil {
		return nil, "this daemon reads no libraries", false
	}
	if team.Company == "" {
		return nil, fmt.Sprintf("team %s names no company library", team.Name), false
	}
	if role.Recipe != "" && team.Recipes == "" {
		return nil, fmt.Sprintf("the role names recipe %s, but team %s names no recipes library", role.Recipe, team.Name), false
	}
	accepted, err := host.Accepted()
	if err != nil {
		return nil, fmt.Sprintf("read the accepted list: %v", err), true
	}

	// Each library the team names is resolved, hashed and found on the list
	// before anything reads its contents.
	libs := map[string]company.Library{}
	hashes := map[string]string{}
	for _, pin := range [][2]string{{"company", team.Company}, {"recipes", team.Recipes}} {
		key, spec := pin[0], pin[1]
		if spec == "" {
			continue
		}
		name, version, _ := strings.Cut(spec, "@")
		lib, err := company.Resolve(host, company.Pin{Team: team.Name, Key: key, Name: name, Version: version})
		if err != nil {
			return nil, err.Error(), localFault(err)
		}
		hash, err := company.TreeHash(lib.Dir)
		if err != nil {
			return nil, fmt.Sprintf("hash %s@%s: %v", lib.Name, lib.Version, err), localFault(err)
		}
		if why := unlisted(accepted, lib.Ident, hash); why != "" {
			return nil, why, false
		}
		libs[key], hashes[key] = lib, hash
	}

	check := company.Request{
		Team: team.Name, Role: role.Name,
		Definition: role.Definition, AllowProposal: role.AllowProposal,
		GlobalHolder: req.holder,
		Company:      libs["company"],
		Params:       map[string]string{},
		Pred: company.Predicates{
			Constructed:       constructedEnvKey,
			AdapterRegistered: func(name string) bool { return m.adapters.Resolve(name).Name() == name },
		},
	}
	if role.Recipe != "" {
		check.Recipes, check.Recipe = libs["recipes"], role.Recipe
	}
	for k := range role.Runtime.Env {
		check.RoleEnv = append(check.RoleEnv, k)
	}
	sort.Strings(check.RoleEnv)
	for k, v := range role.Params {
		switch v := v.(type) {
		case bool:
			check.Params[k] = strconv.FormatBool(v)
		case string:
			check.Params[k] = v
		}
	}
	// A host that says nothing about checks allows none.
	var checks []config.AllowedCheck
	var ceiling time.Duration
	var checksErr error
	if ch, ok := host.(CheckHost); ok {
		checks, ceiling, checksErr = ch.Checks()
		check.Pred.PreflightCeiling = ceiling
	}
	res, err := company.Check(host, check)
	if err != nil {
		return nil, err.Error(), localFault(err)
	}
	// Check reads the trees again; what it read must be what the list accepted.
	if res.CompanyHash != hashes["company"] || (check.Recipe != "" && res.RecipesHash != hashes["recipes"]) {
		return nil, "a library changed while it was being checked", true
	}
	pass := &passedCheck{
		team: team, role: role, holder: req.holder,
		company: libs["company"], recipes: check.Recipes, params: check.Params, result: res,
	}
	if res.Recipe != nil && res.Recipe.Preflight != nil {
		if checksErr != nil {
			return nil, fmt.Sprintf("read the allowed checks: %v", checksErr), localFault(checksErr)
		}
		pass.session = req.session
		if out := m.preflight(c, req, pass, checks, ceiling); out.why != "" {
			return nil, out.why, out.mend
		}
	}
	return pass, "", false
}

// unlisted is the refusal of a library whose name, version and hash are not one
// entry of the list, or "" when they are.
func unlisted(accepted []config.AcceptedLibrary, lib company.Ident, hash string) string {
	if len(accepted) == 0 {
		return fmt.Sprintf("this host has no accepted list; library %s@%s has hash %s", lib.Name, lib.Version, hash)
	}
	for _, a := range accepted {
		if a.Name == lib.Name && a.Version == lib.Version && a.Hash == hash {
			return ""
		}
	}
	return fmt.Sprintf("library %s@%s with hash %s is not on the accepted list", lib.Name, lib.Version, hash)
}

// recipeMayChange reports a name marvel writes that a recipe may still set or
// remove; the launch logs which (operator ruling 2026-11-17).
func recipeMayChange(key string) bool {
	switch key {
	case "MARVEL_WORKDIR", "MARVEL_PREDECESSOR", "MARVEL_HANDOFF_PATH", "MARVEL_HANDOFF_REQUESTED_AT",
		"MARVEL_FIRST_PROMPT", "OTEL_RESOURCE_ATTRIBUTES",
		"DIRECTOR_CLUSTER", "DIRECTOR_GLOBAL_ROLE":
		return true
	}
	return strings.HasPrefix(key, "MARVEL_VIEW_")
}

// constructedEnvKey reports an environment name marvel sets for a seat itself,
// which a recipe may not set.
func constructedEnvKey(key string) bool {
	if recipeMayChange(key) {
		return false
	}
	switch key {
	case "DIRECTOR_AGENT_ID", "DIRECTOR_TEAM", "DIRECTOR_WORKSPACE", "BEADS_ACTOR", "NATS_URL":
		return true
	}
	return strings.HasPrefix(key, "MARVEL_")
}

// refuseLibrary records the standing refusal and reports it when it appears or
// its text changes. The reconcile loop asks every tick, so unlike noteRefusal it
// repeats nothing while the text stays the same.
func (m *Manager) refuseLibrary(sess *api.Session, why string) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + libraryRefusalSuffix
	msg := fmt.Sprintf("not started: %s/%s: %s", sess.Team, sess.Role, why)
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	roleKey := sess.Workspace + "/" + sess.Team + "/" + sess.Role
	_, held := m.store.LibraryHold(roleKey)
	refusal := func() error { return fmt.Errorf("refuse to start session %s: %w", sess.Key(), &CheckRefusal{why}) }
	if why != preflightStopped {
		if m.standing == nil {
			m.standing = map[string]string{}
		}
		m.standing[roleKey] = why
	}
	// A held role that is asked for again and again (a replacement) reports
	// its hold once, even after its standing refusal was cleared.
	if held && m.holdReported[roleKey] == msg {
		return refusal()
	}
	if held {
		if m.holdReported == nil {
			m.holdReported = map[string]string{}
		}
		m.holdReported[roleKey] = msg
	}
	if r := m.refused[key]; r == nil || r.Message != msg {
		m.noteRefusal(sess, key+"#new", RefusalLibrary, events.KindSessionPlacementRefused, "", msg)
		m.refused[key] = m.refused[key+"#new"]
		delete(m.refused, key+"#new")
	}
	return refusal()
}

func (m *Manager) clearLibraryRefusal(roleKey string) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	delete(m.standing, roleKey)
	delete(m.refused, roleKey+libraryRefusalSuffix)
}
