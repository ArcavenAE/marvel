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
	libraryStuck  = "the library check has not finished after 1m; a library folder may not be answering"
	libraryPassed = "the libraries pass, but this marvel checks a definition and does not yet apply it"
)

// libraryCheck is the state of one role's check. At most one runs at a time, so
// a root that never answers holds one goroutine and no more.
type libraryCheck struct {
	inputs  string
	running bool
	verdict string
	at      time.Time
	started time.Time
}

// libraryRequest is what one check reads, copied out of the store.
type libraryRequest struct {
	team api.Team
	role api.Role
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

// checkLibraries refuses the spawn of a role that names a definition. It never
// reads a library itself: the caller holds the controller's lock, so the read
// runs in the background and a later pass takes its answer.
func (m *Manager) checkLibraries(sess *api.Session) error {
	roleKey := sess.Workspace + "/" + sess.Team + "/" + sess.Role
	team, err := m.store.GetTeam(sess.Workspace + "/" + sess.Team)
	i := -1
	if err == nil {
		i = slices.IndexFunc(team.Roles, func(r api.Role) bool { return r.Name == sess.Role })
	}
	// A launch asked for a definition must not go on without the text when an
	// apply has since removed it, or its role.
	if sess.Definition != "" && (i < 0 || team.Roles[i].Definition == "") {
		return m.refuseLibrary(sess, "the role or its definition was removed after this launch was asked for")
	}
	if i < 0 || team.Roles[i].Definition == "" {
		m.clearLibraryRefusal(roleKey)
		return nil
	}
	req := libraryRequest{team: team, role: team.Roles[i]}
	// The check runs beside the store, so it gets maps of its own.
	req.role.Params = maps.Clone(req.role.Params)
	req.role.Runtime.Env = maps.Clone(req.role.Runtime.Env)
	// %#v tells the string "true" from the boolean, and prints maps in key
	// order.
	inputs := fmt.Sprintf("%q %q %q %q %v %#v %#v %q", team.Company, team.Recipes, req.role.Definition,
		req.role.Recipe, req.role.AllowProposal, req.role.Params, req.role.Runtime.Env, req.role.GlobalRole)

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
	// 2.2: a passing verdict may be up to libraryRecheckAfter old. Check again
	// before a launch uses one.
	if !c.running && c.verdict != "" && c.inputs == inputs && m.now().Sub(c.at) < libraryRecheckAfter {
		return m.refuseLibrary(sess, c.verdict)
	}
	if !c.running {
		c.running, c.inputs, c.verdict, c.started = true, inputs, "", m.now()
		go m.runLibraryCheck(c, req)
	}
	if m.now().Sub(c.started) > libraryRecheckAfter {
		return m.refuseLibrary(sess, libraryStuck)
	}
	// The normal first step: no standing record and no event.
	return fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), libraryChecking, ErrPlacementRefused)
}

func (m *Manager) runLibraryCheck(c *libraryCheck, req libraryRequest) {
	var verdict string
	func() {
		// This goroutine has no caller, so a panic here would end the daemon.
		defer func() {
			if p := recover(); p != nil {
				verdict = fmt.Sprintf("the library check failed: %v", p)
			}
		}()
		verdict = m.libraryVerdict(req)
	}()
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	c.running, c.verdict, c.at = false, verdict, m.now()
}

// libraryVerdict is why the role is not started. It is never empty.
func (m *Manager) libraryVerdict(req libraryRequest) string {
	host, team, role := m.Libraries, req.team, req.role
	if host == nil {
		return "this daemon reads no libraries"
	}
	if team.Company == "" {
		return fmt.Sprintf("team %s names no company library", team.Name)
	}
	if role.Recipe != "" && team.Recipes == "" {
		return fmt.Sprintf("the role names recipe %s, but team %s names no recipes library", role.Recipe, team.Name)
	}
	accepted, err := host.Accepted()
	if err != nil {
		return fmt.Sprintf("read the accepted list: %v", err)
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
			return err.Error()
		}
		hash, err := company.TreeHash(lib.Dir)
		if err != nil {
			return fmt.Sprintf("hash %s@%s: %v", lib.Name, lib.Version, err)
		}
		if why := unlisted(accepted, lib.Ident, hash); why != "" {
			return why
		}
		libs[key], hashes[key] = lib, hash
	}

	check := company.Request{
		Team: team.Name, Role: role.Name,
		Definition: role.Definition, AllowProposal: role.AllowProposal,
		// Only the recipe's environment conflict reads this. 2.2 must pass the
		// cluster's admitted role names.
		GlobalHolder: config.ResolvedGlobalRole(role, nil) != "",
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
		return err.Error()
	}
	// Check reads the trees again; what it read must be what the list accepted.
	if res.CompanyHash != hashes["company"] || (check.Recipe != "" && res.RecipesHash != hashes["recipes"]) {
		return "a library changed while it was being checked"
	}
	return libraryPassed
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

// constructedEnvKey reports an environment name marvel sets for a seat itself,
// which a recipe may not set.
func constructedEnvKey(key string) bool {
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
