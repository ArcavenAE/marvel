package session

import (
	"fmt"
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
	"github.com/arcavenae/marvel/internal/runtime"
)

// A role that names a definition must never start without the text it names.
// This file checks the role's libraries against the host's accepted list and
// refuses every such role: a failed check with its reason, a passing one
// because marvel does not apply a definition yet
// (docs/design/companies.md, "Checking a role's libraries").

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
	// libraryRecheckAfter is how long a verdict stands before the libraries are
	// read again. It is counted from when a check ended, and a running check is
	// not replaced, so it does not bound when a change is seen.
	libraryRecheckAfter = time.Minute

	libraryChecking = "libraries are still being checked"
	// A check still running after libraryRecheckAfter is no longer a first
	// step: it is reported, since a dead mount never answers.
	libraryStuck = "the library check has not finished after 1m; a library folder may not be answering"
	// libraryPassFresh is how long a passing check may wait to be used. One
	// pass starts one seat.
	libraryPassFresh = 10 * time.Second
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
	return m.libraryPass(sess, true)
}

// SuccessorRefusal says why a new seat could not take a live one's place now,
// for a caller that would end the live seat first. It is nil for a role with
// no definition and for a seat whose program has already ended. It never
// waits: while a check runs it answers with an error, so ask again later.
func (m *Manager) SuccessorRefusal(live *api.Session) error {
	if live.PaneID == "" {
		return nil
	}
	// An error is a tmux that did not answer, not an ended program: the seat
	// then counts as alive.
	if st, err := m.driver.PaneStatus(live.PaneID); err == nil && (!st.Exists || st.Dead) {
		return nil
	}
	next := *live
	next.Definition = ""
	// The successor takes the role's runtime as it is now, not the one the
	// live seat started with.
	if team, err := m.store.GetTeam(live.Workspace + "/" + live.Team); err == nil {
		for _, r := range team.Roles {
			if r.Name == live.Role {
				next.Runtime = r.Runtime
			}
		}
	}
	if next.Runtime.Command == "" {
		next.Runtime.Command = "claude"
	}
	if next.Runtime.Name == "" {
		next.Runtime.Name = "claude"
	}
	pass, err := m.libraryPass(&next, false)
	if err != nil || pass == nil {
		return err
	}
	_, inContainer, err := m.containerPlacement(&next)
	if err != nil {
		return err
	}
	p, err := m.planDefinition(&next, pass, inContainer)
	if err == nil {
		err = runtime.DefinitionRefusal(p.launch(), pass.role.Runtime.Command, pass.role.Runtime.Args)
	}
	if err != nil {
		return m.refuseLibrary(&next, err.Error())
	}
	return nil
}

// libraryPass is checkLibraries; a caller that only asks leaves the pass for
// the launch to use.
func (m *Manager) libraryPass(sess *api.Session, use bool) (*passedCheck, error) {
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
	c := m.libraryChecks[roleKey]
	if c == nil {
		if m.libraryChecks == nil {
			m.libraryChecks = map[string]*libraryCheck{}
		}
		c = &libraryCheck{}
		m.libraryChecks[roleKey] = c
	}
	if !c.running && c.inputs == inputs {
		age := m.now().Sub(c.at)
		if pass := c.passed; pass != nil {
			fresh := age < libraryPassFresh
			if use || !fresh {
				c.passed = nil
			}
			if fresh {
				if why := m.stillAccepted(pass); why != "" {
					c.verdict, c.at = why, m.now()
					return nil, m.refuseLibrary(sess, why)
				}
				return pass, nil
			}
		} else if c.verdict != "" && age < libraryRecheckAfter {
			return nil, m.refuseLibrary(sess, c.verdict)
		}
	}
	if !c.running {
		c.running, c.inputs, c.verdict, c.passed, c.started = true, inputs, "", nil, m.now()
		go m.runLibraryCheck(c, req, inputs)
	}
	if m.now().Sub(c.started) > libraryRecheckAfter {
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
		return m.refuseLibrary(sess, why)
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
	c.running, c.verdict, c.passed, c.at = false, verdict, pass, m.now()
	// A check that ends after its role is gone leaves nothing behind.
	team, err := m.store.GetTeam(req.team.Key())
	if err != nil || !slices.ContainsFunc(team.Roles, func(r api.Role) bool { return r.Name == req.role.Name }) {
		delete(m.libraryChecks, req.team.Key()+"/"+req.role.Name)
	}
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
		"MARVEL_FIRST_PROMPT", "OTEL_RESOURCE_ATTRIBUTES":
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
