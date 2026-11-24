package session

import (
	"fmt"
	"strings"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/events"
)

// companyRefusalSuffix keys the company pin refusal apart from the others, so
// each clears on its own.
const companyRefusalSuffix = "#company-pin"

// pinOf reads a team's pin string, "name@version" or a bare "name" that follows
// current, into the Pin the resolver takes.
func pinOf(team, key, spec string) company.Pin {
	name, version, _ := strings.Cut(spec, "@")
	return company.Pin{Team: team, Key: key, Name: name, Version: version}
}

// resolveCompany resolves a team's company and recipes pins for one launch and
// records the company on the session as name@version and its tree hash. It
// returns the reason the launch is refused, or "" when the team pins nothing or
// the pins hold. A team that pins nothing reads no root.
//
// The pins are resolved for every role of a pinning team, so a broken pin stops
// the team's roles that name no definition too. Check runs only for a role that
// names a definition, because it has nothing to check without one
// (docs/design/companies.md, "Pinning a team").
func (m *Manager) resolveCompany(sess *api.Session, team api.Team, role api.Role) string {
	if team.Company == "" && team.Recipes == "" {
		return ""
	}
	if m.CompanyEnv == nil {
		return fmt.Sprintf("team %s pins a company or recipes library, and this daemon has no company roots to read", team.Name)
	}
	var lib company.Library
	if team.Company != "" {
		var err error
		if lib, err = company.Resolve(m.CompanyEnv, pinOf(team.Name, "company", team.Company)); err != nil {
			return err.Error()
		}
	}
	if team.Recipes != "" {
		if _, err := company.Resolve(m.CompanyEnv, pinOf(team.Name, "recipes", team.Recipes)); err != nil {
			return err.Error()
		}
	}
	if team.Company == "" {
		return ""
	}
	hash, err := company.TreeHash(lib.Dir)
	if err != nil {
		return fmt.Sprintf("hash %s@%s: %v", lib.Name, lib.Version, err)
	}
	if role.Definition != "" {
		req := company.Request{Team: team.Name, Role: role.Name, Definition: role.Definition, Company: lib}
		if _, err := company.Check(m.CompanyEnv, req); err != nil {
			return err.Error()
		}
	}
	sess.Company = lib.Name + "@" + lib.Version
	sess.CompanyHash = hash
	return ""
}

// refuseCompany records and returns the refusal of a spawn whose team pin could
// not be resolved or checked. The seat is not started. The reconcile loop
// retries every tick, so the refusal stands and is listed by describe until the
// pin holds.
func (m *Manager) refuseCompany(sess *api.Session, why string) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + companyRefusalSuffix
	msg := fmt.Sprintf("not started: %s/%s: %s", sess.Team, sess.Role, why)
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	m.noteRefusal(sess, key, RefusalCompany, events.KindSessionPlacementRefused, "", msg)
	return fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), why, ErrPlacementRefused)
}

// clearCompanyRefusal drops the standing refusal once a spawn gets past the pin.
func (m *Manager) clearCompanyRefusal(sess *api.Session) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	delete(m.refused, sess.Workspace+"/"+sess.Team+"/"+sess.Role+companyRefusalSuffix)
}
