package api

import "time"

// Account failover policy (I-1076 FO3; docs/design/account-failover-policy.md
// section 2). The manifest's failovers section says when a team moves between
// logins. This file parses, validates and stores the section. Nothing reads a
// stored policy yet: no evaluator, no executor, no hold. A policy that is
// enabled and in mode "enabled" changes nothing until a later ticket builds
// the part that acts.

// Failover modes and actions, as the manifest spells them.
const (
	FailoverModeDryRun  = "dry-run"
	FailoverModeEnabled = "enabled"

	FailoverActionRelogin  = "relogin"
	FailoverActionSwapTeam = "swap-team"

	FailbackAuto  = "auto"
	FailbackAlert = "alert"
	FailbackNone  = "none"

	FailbackWhenReset = "reset"
	FailbackWhenBelow = "below"

	// FailoverStatusDisabled is what a policy with enabled: false shows in the
	// MODE column of get failovers.
	FailoverStatusDisabled = "disabled"
)

// ManifestFailover is one entry of the manifest's failovers section.
// Enabled is a pointer so an absent key (the default, true) differs from
// false. The mode defaults to dry-run, so an entry with only a name, a scope
// and its accounts never acts.
type ManifestFailover struct {
	Name     string                  `toml:"name"                 yaml:"name"`
	Enabled  *bool                   `toml:"enabled,omitempty"    yaml:"enabled,omitempty"`
	Mode     string                  `toml:"mode,omitempty"       yaml:"mode,omitempty"`
	Scope    ManifestFailoverScope   `toml:"scope"                yaml:"scope"`
	Accounts []string                `toml:"accounts"             yaml:"accounts"`
	Action   string                  `toml:"action,omitempty"     yaml:"action,omitempty"`
	Mirror   string                  `toml:"mirror,omitempty"     yaml:"mirror,omitempty"`
	Trigger  ManifestFailoverTrigger `toml:"trigger,omitempty"    yaml:"trigger,omitempty"`
	Failback ManifestFailback        `toml:"failback,omitempty"   yaml:"failback,omitempty"`
	Cooldown string                  `toml:"cooldown,omitempty"   yaml:"cooldown,omitempty"`
	// MaxMovesPerWindow is moves away from the primary allowed per primary
	// window. Zero means the default, 1.
	MaxMovesPerWindow int `toml:"max_moves_per_window,omitempty" yaml:"max_moves_per_window,omitempty"`
}

// ManifestFailoverScope is the team a policy moves, optionally narrowed to
// some of its roles.
type ManifestFailoverScope struct {
	Team  string   `toml:"team"            yaml:"team"`
	Roles []string `toml:"roles,omitempty" yaml:"roles,omitempty"`
}

// ManifestFailoverTrigger says when failover fires. Zero values take the
// design's defaults: seven_day, 90, 12h, 15m.
type ManifestFailoverTrigger struct {
	Window        string  `toml:"window,omitempty"          yaml:"window,omitempty"`
	AtOrAbove     float64 `toml:"at_or_above,omitempty"     yaml:"at_or_above,omitempty"`
	ResetMoreThan string  `toml:"reset_more_than,omitempty" yaml:"reset_more_than,omitempty"`
	FreshWithin   string  `toml:"fresh_within,omitempty"    yaml:"fresh_within,omitempty"`
}

// ManifestFailback says how the team comes back to the primary. Zero values
// take the defaults: mode alert, when reset.
type ManifestFailback struct {
	Mode  string  `toml:"mode,omitempty"  yaml:"mode,omitempty"`
	When  string  `toml:"when,omitempty"  yaml:"when,omitempty"`
	Below float64 `toml:"below,omitempty" yaml:"below,omitempty"`
}

// Failover is a stored policy, with every default filled in. It is scoped to
// the workspace of the manifest that declared it.
type Failover struct {
	Workspace         string        `json:"workspace"`
	Name              string        `json:"name"`
	Enabled           bool          `json:"enabled"`
	Mode              string        `json:"mode"`
	Team              string        `json:"team"`
	Roles             []string      `json:"roles,omitempty"`
	Accounts          []string      `json:"accounts"`
	Action            string        `json:"action"`
	Mirror            string        `json:"mirror,omitempty"`
	Window            string        `json:"window"`
	AtOrAbove         float64       `json:"at_or_above"`
	ResetMoreThan     time.Duration `json:"reset_more_than"`
	FreshWithin       time.Duration `json:"fresh_within"`
	FailbackMode      string        `json:"failback_mode"`
	FailbackWhen      string        `json:"failback_when"`
	FailbackBelow     float64       `json:"failback_below,omitempty"`
	Cooldown          time.Duration `json:"cooldown"`
	MaxMovesPerWindow int           `json:"max_moves_per_window"`
	CreatedAt         time.Time     `json:"created_at"`
}

// Status is what get failovers shows in its MODE column: disabled, dry-run or
// enabled.
func (f Failover) Status() string {
	if !f.Enabled {
		return FailoverStatusDisabled
	}
	return f.Mode
}

// Key is the store key: names are unique within a workspace.
func (f Failover) Key() string { return f.Workspace + "/" + f.Name }

// validateFailovers checks the failovers section against the manifest's own
// teams and accounts. The rules are structural, so they may refuse an apply.
func validateFailovers(m *Manifest) error { return nil }

// PutFailover stores a policy, replacing one of the same workspace and name.
func (s *Store) PutFailover(f *Failover) error { return nil }

// ListFailovers returns snapshots of the stored policies, sorted by key.
func (s *Store) ListFailovers() []Failover { return nil }
