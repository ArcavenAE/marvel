package session

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"maps"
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
	// A check that runs out of time is retried after libraryRetryFirst, then
	// after twice as long each time up to libraryRetryMax. After
	// libraryHoldAfter of that the role is held.
	libraryRetryFirst = 30 * time.Second
	libraryRetryMax   = 5 * time.Minute
	libraryHoldAfter  = time.Hour
	libraryTooSlow    = "the library check did not finish within 1m"

	libraryChecking = "libraries are still being checked"
	// A check still running after libraryRecheckAfter is no longer a first
	// step: it is reported, since a dead mount never answers.
	libraryStuck = "the library check has not finished after 1m; a library folder may not be answering"
	// libraryPassFresh is how old a passing check may be when the pane is
	// asked for, counted from its end. One pass starts one seat.
	libraryPassFresh = 30 * time.Second
)

// libraryCheck is the state of one role's check. At most one runs at a time, so
// a root that never answers holds one goroutine and no more.
type libraryCheck struct {
	inputs  string
	running bool
	verdict string
	passed  *passedCheck
	at      time.Time
	started time.Time
	// pause is how long verdict stands before the next check.
	pause time.Duration
	// firstTimeout is when the current run of timeouts began, or zero.
	firstTimeout time.Time
}

// refusePass refuses a start that had passed its check, holding the role first
// so that the one report names the command that releases it.
func (m *Manager) refusePass(sess *api.Session, pass *passedCheck, why string) error {
	if !isRun(pass.role) {
		why = m.holdLibrary(sess.Workspace+"/"+sess.Team+"/"+sess.Role, pass.inputs, why)
	}
	return m.refuseLibrary(sess, why)
}

// libraryRequest is what one check reads, copied out of the store.
type libraryRequest struct {
	team   api.Team
	role   api.Role
	holder bool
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
	req.holder = m.Bus != nil && m.Bus.GlobalRole(req.role) != ""
	// The check runs beside the store, so it gets maps of its own.
	req.role.Params = maps.Clone(req.role.Params)
	req.role.Runtime.Env = maps.Clone(req.role.Runtime.Env)
	// %#v tells the string "true" from the boolean, and prints maps in key
	// order.
	run := req.role.Runtime
	inputs = fmt.Sprintf("%q %q %q %q %v %#v %#v %v %q %q %q %q", team.Company, team.Recipes, req.role.Definition,
		req.role.Recipe, req.role.AllowProposal, req.role.Params, run.Env, req.holder, run.Name, run.Command, run.Args, run.Backend)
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
		if hold.Inputs == inputsHash(inputs) {
			return nil, m.refuseLibrary(sess, hold.Reason)
		}
		// An apply changed what the check read. A delete that fails leaves a
		// row that no longer matches, and the next hold writes over it.
		if err := m.store.DeleteLibraryHold(roleKey); err != nil {
			log.Printf("session: %v", err)
		}
	}
	c := m.libraryChecks[roleKey]
	if c == nil {
		if m.libraryChecks == nil {
			m.libraryChecks = map[string]*libraryCheck{}
		}
		c = &libraryCheck{}
		m.libraryChecks[roleKey] = c
	}
	if !c.running && c.inputs != inputs {
		c.pause, c.firstTimeout = 0, time.Time{}
	}
	if !c.running && c.inputs == inputs {
		age := m.now().Sub(c.at)
		if pass := c.passed; pass != nil {
			c.passed = nil
			if m.now().Sub(pass.at) < libraryPassFresh {
				if why := m.stillAccepted(pass); why != "" {
					c.verdict, c.at, c.pause = why, m.now(), libraryRecheckAfter
					return nil, m.refusePass(sess, pass, why)
				}
				return pass, nil
			}
		} else if c.verdict != "" && age < c.pause {
			return nil, m.refuseLibrary(sess, c.verdict)
		}
	}
	if !c.running {
		c.running, c.inputs, c.verdict, c.passed, c.started = true, inputs, "", nil, m.now()
		go m.runLibraryCheck(c, req, inputs)
	}
	if m.now().Sub(c.started) > libraryCheckLimit {
		return nil, m.refuseLibrary(sess, libraryStuck)
	}
	// The normal first step: no standing record and no event.
	return nil, fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), libraryChecking, ErrPlacementRefused)
}

// stillAccepted says why a passed check may no longer be used: the accepted
// list, read again, has to name the same trees.
func (m *Manager) stillAccepted(pass *passedCheck) string {
	accepted, err := m.Libraries.Accepted()
	if err != nil {
		return fmt.Sprintf("read the accepted list: %v", err)
	}
	if why := unlisted(accepted, pass.company.Ident, pass.result.CompanyHash); why != "" {
		return why
	}
	if pass.recipes.Name != "" {
		return unlisted(accepted, pass.recipes.Ident, pass.result.RecipesHash)
	}
	return ""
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
	if why := m.stillAccepted(pass); why != "" {
		return m.refusePass(sess, pass, why)
	}
	return nil
}

func (m *Manager) runLibraryCheck(c *libraryCheck, req libraryRequest, inputs string) {
	var verdict string
	var pass *passedCheck
	func() {
		// This goroutine has no caller, so a panic here would end the daemon.
		defer func() {
			if p := recover(); p != nil {
				verdict = fmt.Sprintf("the library check failed: %v", p)
			}
		}()
		pass, verdict = m.libraryVerdict(req)
		if pass != nil {
			pass.inputs = inputs
		}
	}()
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	now := m.now()
	slow := !c.started.IsZero() && now.Sub(c.started) > libraryCheckLimit
	if slow {
		pass, verdict = nil, libraryTooSlow
	}
	c.running, c.verdict, c.passed, c.at = false, verdict, pass, now
	if pass != nil {
		pass.at = c.at
	}
	roleKey := req.team.Key() + "/" + req.role.Name
	// A check that ends after its role is gone leaves nothing behind.
	team, err := m.store.GetTeam(req.team.Key())
	if err != nil || !slices.ContainsFunc(team.Roles, func(r api.Role) bool { return r.Name == req.role.Name }) {
		delete(m.libraryChecks, roleKey)
		return
	}
	switch {
	case verdict == "":
		c.pause, c.firstTimeout = 0, time.Time{}
	case isRun(req.role):
		c.pause = libraryRecheckAfter
	case !slow:
		// Waiting cannot mend it.
		m.holdLibrary(roleKey, inputs, verdict)
		c.pause, c.firstTimeout = 0, time.Time{}
	default:
		if c.firstTimeout.IsZero() {
			c.firstTimeout, c.pause = now, libraryRetryFirst
		} else {
			c.pause = min(2*c.pause, libraryRetryMax)
		}
		if now.Sub(c.firstTimeout) >= libraryHoldAfter {
			m.holdLibrary(roleKey, inputs, verdict)
		}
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
	if err := m.store.PutLibraryHold(api.LibraryHold{Key: roleKey, Inputs: inputsHash(inputs), Reason: why}); err != nil {
		log.Printf("session: keep the library hold of %s: %v", roleKey, err)
	}
	return why
}

// ReleaseLibraryHold forgets a role's hold and its retry record, so the next
// spawn checks the libraries again. released says there was either. A hold that
// could not be deleted stands, and is the error.
func (m *Manager) ReleaseLibraryHold(workspace, team, role string) (released bool, err error) {
	key := workspace + "/" + team + "/" + role
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	_, released = m.store.LibraryHold(key)
	if err := m.store.DeleteLibraryHold(key); err != nil {
		return false, err
	}
	c := m.libraryChecks[key]
	if c == nil {
		return released, nil
	}
	released = released || !c.firstTimeout.IsZero()
	if c.running {
		// The entry stays, so a role has one check at a time.
		c.pause, c.firstTimeout = 0, time.Time{}
	} else {
		delete(m.libraryChecks, key)
	}
	return released, nil
}

// LibraryHolds lists the held roles.
func (m *Manager) LibraryHolds() []api.LibraryHold { return m.store.LibraryHolds() }

// holdVerdict keeps why a start from a passed check failed as the check's
// answer for the same inputs, unless a newer check has started or ended. A
// refusal that holds the role has already recorded the hold (refusePass).
func (m *Manager) holdVerdict(sess *api.Session, pass *passedCheck, failed error) {
	why := strings.TrimPrefix(failed.Error(), "refuse to start session "+sess.Key()+": ")
	why = strings.TrimSuffix(why, ": "+ErrPlacementRefused.Error())
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	c := m.libraryChecks[sess.Workspace+"/"+sess.Team+"/"+sess.Role]
	if c == nil || c.running || c.inputs != pass.inputs || !c.at.Equal(pass.at) {
		return
	}
	c.passed, c.verdict, c.at, c.pause = nil, why, m.now(), libraryRecheckAfter
}

// libraryVerdict is the passed check, or why the role is not started.
func (m *Manager) libraryVerdict(req libraryRequest) (*passedCheck, string) {
	host, team, role := m.Libraries, req.team, req.role
	if host == nil {
		return nil, "this daemon reads no libraries"
	}
	if team.Company == "" {
		return nil, fmt.Sprintf("team %s names no company library", team.Name)
	}
	if role.Recipe != "" && team.Recipes == "" {
		return nil, fmt.Sprintf("the role names recipe %s, but team %s names no recipes library", role.Recipe, team.Name)
	}
	accepted, err := host.Accepted()
	if err != nil {
		return nil, fmt.Sprintf("read the accepted list: %v", err)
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
			return nil, err.Error()
		}
		hash, err := company.TreeHash(lib.Dir)
		if err != nil {
			return nil, fmt.Sprintf("hash %s@%s: %v", lib.Name, lib.Version, err)
		}
		if why := unlisted(accepted, lib.Ident, hash); why != "" {
			return nil, why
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
	res, err := company.Check(host, check)
	if err != nil {
		return nil, err.Error()
	}
	// Check reads the trees again; what it read must be what the list accepted.
	if res.CompanyHash != hashes["company"] || (check.Recipe != "" && res.RecipesHash != hashes["recipes"]) {
		return nil, "a library changed while it was being checked"
	}
	return &passedCheck{
		team: team, role: role, holder: req.holder,
		company: libs["company"], recipes: check.Recipes, params: check.Params, result: res,
	}, ""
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
	if r := m.refused[key]; r == nil || r.Message != msg {
		m.noteRefusal(sess, key+"#new", RefusalLibrary, events.KindSessionPlacementRefused, "", msg)
		m.refused[key] = m.refused[key+"#new"]
		delete(m.refused, key+"#new")
	}
	return fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), why, ErrPlacementRefused)
}

func (m *Manager) clearLibraryRefusal(roleKey string) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	delete(m.refused, roleKey+libraryRefusalSuffix)
}
