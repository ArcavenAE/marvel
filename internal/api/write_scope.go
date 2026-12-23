package api

// A role's write scope (docs/design/seat-write-scope.md). The manifest names
// write_paths; apply records what each entry is on this host, and a launch
// renders its profile from that record.

// ScopeEntry is one recorded entry of write_paths: its real path, and whether
// it is a folder or one file.
type ScopeEntry struct {
	Path   string `json:"path" toml:"path"`
	Folder bool   `json:"folder" toml:"folder"`
}

// WriteScope is what apply recorded for a role that declares write_paths.
// GitDir is the .git folder of the role's own clone when an entry lists it; it
// is not among Entries.
type WriteScope struct {
	WorkDir string       `json:"workdir" toml:"workdir"`
	Entries []ScopeEntry `json:"entries,omitempty" toml:"entries,omitempty"`
	GitDir  string       `json:"git_dir,omitempty" toml:"git_dir,omitempty"`
}

// ScopeHost is what the scope checks need to know about the host.
type ScopeHost struct {
	GOOS       string
	Home       string // the home of the user marvel runs as
	MarvelHome string
	// CodexOverride returns the first codex argument that would set a sandbox
	// or approval posture, or "".
	CodexOverride func(args []string) string
}

// RecordWriteScopes runs every apply refusal of section 3 for each role that
// declares write_paths, and records what each entry is. existing are the teams
// the daemon already holds.
func (m *Manifest) RecordWriteScopes(h ScopeHost, existing []Team) error {
	return nil
}

// CheckScopeAtStart holds a launch whose recorded scope is no longer what apply
// recorded. all are the daemon's teams.
func CheckScopeAtStart(h ScopeHost, team Team, role Role, all []Team) error {
	return nil
}
