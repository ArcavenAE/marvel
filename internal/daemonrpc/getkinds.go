package daemonrpc

import (
	"slices"
	"strings"
)

// GetKind is one kind of resource `marvel get` reads. The CLI's get command,
// the daemon's get handler, the help text and the unknown-kind error all read
// this one table, so they cannot disagree about which kinds exist
// (aae-orc-f6y69).
type GetKind struct {
	// Name is the canonical name, the one help and errors print.
	Name string
	// Aliases are the other names the kind answers to.
	Aliases []string
	// Method is the RPC that reads the kind: MethodGet for most, MethodHostVitals
	// for vitals.
	Method string
	// Hidden marks a kind the daemon answers that a user does not type as a
	// get kind: team-load, which is `get teams --load`.
	Hidden bool
	// Output is true when `-o json|yaml` applies to the kind.
	Output bool
	// Watch is true when `-w` applies to the kind.
	Watch bool
	// FanOut is true when `--cluster a,b` and `--all-clusters` apply to the
	// kind. It records what main does: sessions, teams, workspaces, schedules and vitals. Each later
	// ticket that adds a kind's fan-out flips its column (R11, aae-orc-f6y69).
	FanOut bool
}

// GetKinds is the table, in the order help prints it.
var GetKinds = []GetKind{
	{Name: "sessions", Aliases: []string{"session"}, Method: MethodGet, Output: true, Watch: true, FanOut: true},
	{Name: "teams", Aliases: []string{"team"}, Method: MethodGet, Output: true, FanOut: true},
	{Name: "workspaces", Aliases: []string{"workspace"}, Method: MethodGet, Output: true, FanOut: true},
	{Name: "endpoints", Aliases: []string{"endpoint"}, Method: MethodGet},
	{Name: "policies", Aliases: []string{"policy"}, Method: MethodGet},
	{Name: "credentials", Aliases: []string{"credential"}, Method: MethodGet},
	{Name: "budgets", Aliases: []string{"budget"}, Method: MethodGet, Output: true},
	{Name: "schedules", Aliases: []string{"schedule"}, Method: MethodGet, FanOut: true},
	{Name: "failovers", Aliases: []string{"failover"}, Method: MethodGet},
	{Name: "account-readings", Method: MethodGet},
	{Name: "account-logins", Method: MethodGet},
	{Name: "keychain-access", Method: MethodGet, Hidden: true},
	{Name: "vitals", Method: MethodHostVitals, FanOut: true},
	{Name: "register", Aliases: []string{"registers"}, Method: MethodGet},
	{Name: "team-load", Method: MethodGet, Hidden: true},
}

// FindGetKind returns the kind a name belongs to, by its canonical name or an
// alias, exactly as typed.
func FindGetKind(name string) (GetKind, bool) {
	for _, k := range GetKinds {
		if k.Name == name || slices.Contains(k.Aliases, name) {
			return k, true
		}
	}
	return GetKind{}, false
}

// GetKindNames is the canonical names of the kinds a user types, in table
// order. It leaves out hidden kinds.
func GetKindNames() []string {
	var names []string
	for _, k := range GetKinds {
		if !k.Hidden {
			names = append(names, k.Name)
		}
	}
	return names
}

// WatchKindNames is the canonical names of the kinds `-w` applies to.
func WatchKindNames() []string {
	var names []string
	for _, k := range GetKinds {
		if k.Watch {
			names = append(names, k.Name)
		}
	}
	return names
}

// UnknownGetKindError is the words for a name that is not a get kind. It names
// every kind the table has, so the reader sees what is valid.
func UnknownGetKindError(name string) string {
	return "unknown resource type: " + name + " (valid: " + strings.Join(GetKindNames(), ", ") + ")"
}

// FanOutKindNames is the canonical names of the kinds that fan out across
// clusters, in table order.
func FanOutKindNames() []string {
	var names []string
	for _, k := range GetKinds {
		if k.FanOut {
			names = append(names, k.Name)
		}
	}
	return names
}
