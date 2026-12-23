package session

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime"
)

// A codex home belongs to one login and one write scope
// (docs/design/seat-write-scope.md section 2): a server left in a home by a
// seat with other limits must not be at a new seat's socket.

// The fixed words that stand where the rule names what differs from seat to
// seat.
const (
	scopeDigestHome    = "/marvel-scope-home"
	scopeDigestSession = "marvel-scope-session"
)

// scopeDigest is the digest of the write rule a role renders to, or "" for a
// role with no write_paths, which is what a record made before the key holds.
func scopeDigest(role *api.Role, spec runtime.SessionHomeSpec) (string, error) {
	if role == nil || role.WritePaths == nil || role.WriteScope == nil {
		return "", nil
	}
	rule := writeRule{HarnessHome: scopeDigestHome, Scope: *role.WriteScope}
	if len(spec.LinkIn) > 0 {
		rule.LoginFile = filepath.Join(spec.Source, spec.LinkIn[0])
	}
	if role.Shift != nil && strings.Contains(filepath.Dir(role.Shift.Handoff), "{session}") {
		path, err := api.ExpandHandoffPath(role.Shift.Handoff, scopeDigestSession)
		if err != nil {
			return "", err
		}
		rule.HandoffDir = filepath.Dir(path)
	}
	block, err := writeBlock(rule)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(block))
	return hex.EncodeToString(sum[:]), nil
}
