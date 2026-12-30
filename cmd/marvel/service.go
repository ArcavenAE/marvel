package main

import (
	"path/filepath"

	"github.com/arcavenae/marvel/internal/api"
)

// defaultHomeWord is what the home field prints for a session on the harness's
// own default home. A home whose last element is literally this word always
// prints in full, so it cannot read as the default.
const defaultHomeWord = "default-home"

// unknownWord is what a cell says where marvel cannot tell.
const unknownWord = "?"

// tmuxMark trails a home that came from the tmux environment, which no
// manifest names.
const tmuxMark = " (tmux)"

// loginDirWord is what CRED says for a seat whose role or declared account
// names a login home and no credential helper. It is a declaration, never a
// claim that the login was checked.
const loginDirWord = "login-dir"

// serviceHomes counts, per cluster, which cleaned account homes share each last
// element. It is built once over a whole reply and handed to every row, so a
// collision reads the same in the table, the legend scan and the tally, and the
// width fit that trims and re-renders cannot change a cell.
type serviceHomes map[string]map[string]map[string]bool

// countServiceHomes records every home in the reply by cluster and last element.
func countServiceHomes(sessions []api.Session) serviceHomes {
	h := serviceHomes{}
	for _, s := range sessions {
		home, _, _ := serviceHomeOf(s)
		if home == "" {
			continue
		}
		last := filepath.Base(home)
		if h[s.Cluster] == nil {
			h[s.Cluster] = map[string]map[string]bool{}
		}
		if h[s.Cluster][last] == nil {
			h[s.Cluster][last] = map[string]bool{}
		}
		h[s.Cluster][last][home] = true
	}
	return h
}

// collides reports whether two distinct homes in the cluster share last.
func (h serviceHomes) collides(cluster, last string) bool {
	return len(h[cluster][last]) > 1
}

// loginCell is the login label the operator declared on the role or team, or a
// dash. It is declared and never checked against the real login, and nothing
// gates on it.
func loginCell(s api.Session) string {
	if s.Runtime.AccountLabel == "" {
		return "-"
	}
	return placeholderCell(s.Runtime.AccountLabel)
}

// placeholderWord is what a cell says in place of the redaction marker a tracked
// copy of a manifest carries where a secret or path was removed. The marker is
// never a real value, so the cell says the value is unset, in words.
const placeholderWord = "unset (placeholder)"

// placeholderCell is v, or placeholderWord when v is the redaction marker.
func placeholderCell(v string) string {
	if api.IsEnvPlaceholder(v) {
		return placeholderWord
	}
	return v
}

// singleClusterName is the cluster a one-cluster read asked for, set by get
// for the length of the command. Empty when a socket chose the daemon.
var singleClusterName string

// clusterCell is the cluster a row was read from, else the one cluster this
// read named, else a dash. It leaves Session.Cluster alone, which KEY reads.
func clusterCell(s api.Session) string {
	switch {
	case s.Cluster != "":
		return s.Cluster
	case singleClusterName != "":
		return singleClusterName
	}
	return "-"
}

// serviceBackend is the backend as resolved, with the intent only where it
// differs. An empty intent is never a mismatch, and subscription resolves to
// the default backend, so that pair is not one either.
func serviceBackend(s api.Session) string {
	resolved, intended := s.BackendResolved, s.BackendIntended
	switch {
	case resolved == "":
		return "-"
	case intended == "", intended == resolved:
		return string(resolved)
	case intended == api.BackendSubscription && resolved == api.BackendDefaultName:
		return string(api.BackendSubscription)
	default:
		return string(resolved) + "!" + string(intended)
	}
}

// declaresLoginHome reports whether a claude seat's login home was declared, by
// its role or by the account it was put on. A record from before the home
// record goes by the role env. A home from the tmux environment is not declared.
func declaresLoginHome(s api.Session) bool {
	if s.Runtime.Name != "claude" {
		return false
	}
	switch s.HomeSource {
	case api.HomeFromRole, api.HomeFromAccount:
		return s.HomePath != ""
	case "":
		return api.ClaudeConfigDirEnv(s) != ""
	}
	return false
}

// serviceSource is the credential source as stored, in words for the display;
// the record and the account key keep the stored value. For an ambient session
// it carries the bearer variable names the tmux environment held at spawn:
// ambient:api-key+oauth-token. A record from before the field, and one that
// found none, print plain ambient; a value the closed set does not hold prints
// ambient:? and never its own text, since a reply can come from another daemon
// version.
//
// Where a login home was declared, a seat that was checked and held no name
// reads login-dir, an inherited name that outranks the home reads
// ambient:<kinds>!login-dir, and login-dir:? says marvel does not know whether
// one does: the names were never checked, or tmux could not say. A codex seat
// prints ? for ambient, since marvel has no classifier for how it obtains its
// credential. The cell names; it does not gate anything.
func serviceSource(s api.Session) string {
	if s.BackendCredentialSource == "" {
		return "-"
	}
	src := string(s.BackendCredentialSource)
	if s.BackendCredentialSource != api.BackendCredentialAmbient {
		return src
	}
	if s.Runtime.Name == "codex" {
		return unknownWord
	}
	declared := declaresLoginHome(s)
	switch b := s.AmbientBearer; {
	case b == "" && !declared:
		return src
	case b == api.AmbientBearerNone:
		if declared {
			return loginDirWord
		}
		return src
	case b == "", b == api.AmbientBearerUnknown, !api.ValidAmbientBearer(b):
		if declared {
			return loginDirWord + ":" + unknownWord
		}
		return src + ":" + unknownWord
	default:
		if declared {
			return src + ":" + b + "!" + loginDirWord
		}
		return src + ":" + b
	}
}

// serviceHomeOf is the cleaned home a session's login is selected by, "" for
// the harness default. seen is false where marvel cannot tell. A claude seat
// goes by its spawn record, so an account override shows the home the launch
// used; codex and goose go by the recorded account home, as the account key does.
func serviceHomeOf(s api.Session) (home string, seen, fromTmux bool) {
	if s.Runtime.Name != "claude" || s.AccountHome != "" {
		return clientAccountKey(s).ConfigHome, true, false
	}
	clean := func(path string) string {
		if path == "" {
			return ""
		}
		return filepath.Clean(path)
	}
	switch s.HomeSource {
	case api.HomeFromRole, api.HomeFromAccount:
		return clean(s.HomePath), true, false
	case api.HomeFromTmux:
		return clean(s.HomePath), true, true
	case api.HomeNone:
		return "", true, false
	case "":
		// A record from before the home record.
		if dir := api.ClaudeConfigDirEnv(s); dir != "" {
			return clean(dir), true, false
		}
	}
	return "", false, false
}

// serviceHome is the last element of the home, or the whole path where another
// home in the same cluster shares that element. A home from the tmux
// environment is marked, and one marvel cannot see prints ?.
func serviceHome(s api.Session, homes serviceHomes) string {
	home, seen, fromTmux := serviceHomeOf(s)
	if !seen {
		return unknownWord
	}
	cell := defaultHomeWord
	switch {
	case home == "":
	case api.IsEnvPlaceholder(home):
		cell = placeholderWord
	default:
		last := filepath.Base(home)
		cell = last
		if last == defaultHomeWord || last == unknownWord || homes.collides(s.Cluster, last) {
			cell = home
		}
	}
	if fromTmux {
		cell += tmuxMark
	}
	return cell
}
