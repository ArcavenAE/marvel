package api

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// Account failover policy (I-1076 FO3; docs/design/account-failover-policy.md
// section 2). The manifest's failovers section says when a team moves between
// logins. This file parses, validates and stores the section. The daemon
// evaluates a stored policy and records what it would do (failover_eval.go).
// There is no executor yet: a policy that is enabled and in mode "enabled"
// moves nothing.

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
	// AllowNoHandoff lets an enabled relogin policy cover a role that
	// declares no handoff (design section 5.1).
	AllowNoHandoff bool `toml:"allow_no_handoff,omitempty" yaml:"allow_no_handoff,omitempty"`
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
	// Source is the manifest source ("<host>:<path>") that declared the policy;
	// empty when the apply carried none.
	Source         string `json:"source,omitempty"`
	AllowNoHandoff bool   `json:"allow_no_handoff,omitempty"`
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

// failoverReadingProducers are the harnesses whose seats send an account
// reading: claude through its statusline (cmd/marvel/accountlimits.go) and
// codex through its rollout log (internal/runtime/codex/ratelimits.go). A policy
// whose primary is on any other harness could never see its trigger, so it
// is refused rather than left to hold on no reading (design section 9).
var failoverReadingProducers = map[string]bool{"claude": true, "codex": true}

// failoverWindows are the account windows a trigger may read.
var failoverWindows = map[string]bool{"seven_day": true, "five_hour": true}

const (
	failoverDefaultAtOrAbove    = 90
	failoverDefaultResetMore    = 12 * time.Hour
	failoverDefaultCooldown     = 12 * time.Hour
	failoverMinCooldown         = time.Hour
	failoverDefaultMaxMoves     = 1
	failoverDefaultWindow       = "seven_day"
	failoverDefaultFailbackMode = FailbackAlert
	failoverDefaultFailbackWhen = FailbackWhenReset
)

// failoverHarness is the harness a role runs: its image, else its command.
func failoverHarness(r ManifestRole) string {
	if r.Runtime.Image != "" {
		return r.Runtime.Image
	}
	return r.Runtime.Command
}

// parseFailoverDuration reads an optional duration key; an empty value is the
// default.
func parseFailoverDuration(at, key, v string, def time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s.%s %q is not a duration (for example 12h)", at, key, v)
	}
	return d, nil
}

// resolveFailover fills a manifest policy's defaults and checks every field
// that needs no other part of the manifest. validateFailovers adds the checks
// that do.
func resolveFailover(at, workspace string, mf ManifestFailover) (Failover, error) {
	f := Failover{
		Workspace: workspace,
		Name:      mf.Name,
		Enabled:   mf.Enabled == nil || *mf.Enabled,
		Mode:      mf.Mode,
		Team:      mf.Scope.Team,
		Roles:     slices.Clone(mf.Scope.Roles),
		Accounts:  slices.Clone(mf.Accounts),
		Action:    mf.Action,
		Mirror:    mf.Mirror,
		Window:    mf.Trigger.Window,
		AtOrAbove: mf.Trigger.AtOrAbove,

		FailbackMode:      mf.Failback.Mode,
		FailbackWhen:      mf.Failback.When,
		FailbackBelow:     mf.Failback.Below,
		MaxMovesPerWindow: mf.MaxMovesPerWindow,
		AllowNoHandoff:    mf.AllowNoHandoff,
	}
	if f.Mode == "" {
		f.Mode = FailoverModeDryRun
	}
	if f.Mode != FailoverModeDryRun && f.Mode != FailoverModeEnabled {
		return f, fmt.Errorf("%s.mode %q is not valid (%s or %s)", at, f.Mode, FailoverModeDryRun, FailoverModeEnabled)
	}
	defaulted := f.Action == ""
	if defaulted {
		f.Action = FailoverActionSwapTeam
	}
	if f.Action != FailoverActionRelogin && f.Action != FailoverActionSwapTeam {
		return f, fmt.Errorf("%s.action %q is not valid (%s or %s)", at, f.Action, FailoverActionRelogin, FailoverActionSwapTeam)
	}
	if f.Action == FailoverActionSwapTeam && f.Mirror == "" {
		if defaulted {
			return f, fmt.Errorf("%s.mirror is required: action is not set, so it is %s; name the second team in mirror, or set action: %s", at, FailoverActionSwapTeam, FailoverActionRelogin)
		}
		return f, fmt.Errorf("%s.mirror is required when action is %s: name the second team", at, FailoverActionSwapTeam)
	}
	if f.Action == FailoverActionRelogin && f.Mirror != "" {
		return f, fmt.Errorf("%s.mirror applies only to action %s", at, FailoverActionSwapTeam)
	}
	if f.Window == "" {
		f.Window = failoverDefaultWindow
	}
	if !failoverWindows[f.Window] {
		return f, fmt.Errorf("%s.trigger.window %q is not a window an account reading carries (seven_day or five_hour)", at, f.Window)
	}
	if f.AtOrAbove == 0 {
		f.AtOrAbove = failoverDefaultAtOrAbove
	}
	if f.AtOrAbove <= 0 || f.AtOrAbove > 100 {
		return f, fmt.Errorf("%s.trigger.at_or_above %v must be above 0 and at most 100", at, f.AtOrAbove)
	}
	var err error
	if f.ResetMoreThan, err = parseFailoverDuration(at, "trigger.reset_more_than", mf.Trigger.ResetMoreThan, failoverDefaultResetMore); err != nil {
		return f, err
	}
	if f.ResetMoreThan < 0 {
		return f, fmt.Errorf("%s.trigger.reset_more_than must not be negative", at)
	}
	if f.FreshWithin, err = parseFailoverDuration(at, "trigger.fresh_within", mf.Trigger.FreshWithin, ReadingMaxAge); err != nil {
		return f, err
	}
	if f.FreshWithin <= 0 || f.FreshWithin > ReadingMaxAge {
		return f, fmt.Errorf("%s.trigger.fresh_within %s must be above 0 and at most %s, the age after which a reading is stale", at, f.FreshWithin, ReadingMaxAge)
	}
	if f.FailbackMode == "" {
		f.FailbackMode = failoverDefaultFailbackMode
	}
	switch f.FailbackMode {
	case FailbackAuto, FailbackAlert, FailbackNone:
	default:
		return f, fmt.Errorf("%s.failback.mode %q is not valid (auto, alert or none)", at, f.FailbackMode)
	}
	if f.FailbackWhen == "" {
		f.FailbackWhen = failoverDefaultFailbackWhen
	}
	switch f.FailbackWhen {
	case FailbackWhenReset:
		if f.FailbackBelow != 0 {
			return f, fmt.Errorf("%s.failback.below applies only when failback.when is %s", at, FailbackWhenBelow)
		}
	case FailbackWhenBelow:
		if f.FailbackBelow <= 0 {
			return f, fmt.Errorf("%s.failback.below is required when failback.when is %s", at, FailbackWhenBelow)
		}
		if f.FailbackBelow >= f.AtOrAbove {
			return f, fmt.Errorf("%s.failback.below %v must be lower than trigger.at_or_above %v: with no gap the policy would move back and forth", at, f.FailbackBelow, f.AtOrAbove)
		}
	default:
		return f, fmt.Errorf("%s.failback.when %q is not valid (reset or below)", at, f.FailbackWhen)
	}
	if f.Cooldown, err = parseFailoverDuration(at, "cooldown", mf.Cooldown, failoverDefaultCooldown); err != nil {
		return f, err
	}
	if f.Cooldown < failoverMinCooldown {
		return f, fmt.Errorf("%s.cooldown %s is under the %s minimum", at, f.Cooldown, failoverMinCooldown)
	}
	if f.MaxMovesPerWindow == 0 {
		f.MaxMovesPerWindow = failoverDefaultMaxMoves
	}
	if f.MaxMovesPerWindow < 0 {
		return f, fmt.Errorf("%s.max_moves_per_window %d must not be negative", at, f.MaxMovesPerWindow)
	}
	return f, nil
}

// failoverScopesOverlap reports whether two policies of one workspace could
// move the same role: the same team, and either one covers the whole team or
// their role lists meet.
func failoverScopesOverlap(a, b Failover) bool {
	if a.Workspace != b.Workspace || a.Team != b.Team {
		return false
	}
	if len(a.Roles) == 0 || len(b.Roles) == 0 {
		return true
	}
	for _, r := range a.Roles {
		if slices.Contains(b.Roles, r) {
			return true
		}
	}
	return false
}

// resolveFailovers resolves every policy of a manifest, with the defaults
// filled in, after validating the section.
func (m *Manifest) resolveFailovers() ([]Failover, error) {
	out := make([]Failover, 0, len(m.Failovers))
	for i, mf := range m.Failovers {
		f, err := resolveFailover(fmt.Sprintf("parse manifest: failover[%d]", i), m.Workspace.Name, mf)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// errCodexFailover is the refusal for a policy that scopes a codex role or lists
// a codex account. A declared codex account stays valid; only a policy naming one
// is refused, until the codex design lands (aae-orc-fzkmh).
const errCodexFailover = "codex failover is not designed yet (aae-orc-fzkmh); a policy naming a codex role or account is refused"

// validateFailovers checks the failovers section against the manifest's own
// teams and accounts. The rules are structural, so they may refuse an apply:
// each policy's own fields, then every account it lists (declared here, of the
// scope's harness, the first one metered and on a harness that sends a
// reading), the scope's team and roles, the mirror of a swap-team, and that no
// two scopes meet. An account list is only checked for shape: whether a path is
// a real login is not something marvel can see without reading the credential.
func validateFailovers(m *Manifest) error {
	if len(m.Failovers) == 0 {
		return nil
	}
	accounts := make(map[string]ManifestAccount, len(m.Accounts))
	for _, a := range m.Accounts {
		accounts[a.Name] = a
	}
	teams := make(map[string]ManifestTeam, len(m.Teams))
	for _, t := range m.Teams {
		teams[t.Name] = t
	}
	resolved := make([]Failover, 0, len(m.Failovers))
	seen := make(map[string]bool, len(m.Failovers))
	for i, mf := range m.Failovers {
		at := fmt.Sprintf("parse manifest: failover[%d]", i)
		if mf.Name == "" {
			return fmt.Errorf("%s.name is required", at)
		}
		if err := ValidateName("failover", mf.Name); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		if seen[mf.Name] {
			return fmt.Errorf("%s.name %q is duplicated", at, mf.Name)
		}
		seen[mf.Name] = true
		f, err := resolveFailover(at, m.Workspace.Name, mf)
		if err != nil {
			return err
		}
		if f.Team == "" {
			return fmt.Errorf("%s.scope.team is required", at)
		}
		team, ok := teams[f.Team]
		if !ok {
			return fmt.Errorf("%s.scope.team %q is not a team of this manifest", at, f.Team)
		}
		harnesses := map[string]bool{}
		for _, role := range f.Roles {
			idx := slices.IndexFunc(team.Roles, func(r ManifestRole) bool { return r.Name == role })
			if idx < 0 {
				return fmt.Errorf("%s.scope.roles names %q, which team %q does not have", at, role, f.Team)
			}
			harnesses[failoverHarness(team.Roles[idx])] = true
		}
		if len(f.Roles) == 0 {
			for _, r := range team.Roles {
				harnesses[failoverHarness(r)] = true
			}
		}
		if harnesses["codex"] {
			return fmt.Errorf("%s: %s", at, errCodexFailover)
		}
		if len(harnesses) != 1 {
			return fmt.Errorf("%s.scope runs more than one harness (%v): narrow it with scope.roles to roles of one harness", at, sortedKeys(harnesses))
		}
		harness := sortedKeys(harnesses)[0]
		if len(f.Accounts) < 2 {
			return fmt.Errorf("%s.accounts needs at least two accounts, the primary first", at)
		}
		listed := map[string]bool{}
		for _, name := range f.Accounts {
			if listed[name] {
				return fmt.Errorf("%s.accounts lists %q twice", at, name)
			}
			listed[name] = true
			a, ok := accounts[name]
			if !ok {
				return fmt.Errorf("%s.accounts names %q, which the manifest does not declare", at, name)
			}
			if a.Harness == "codex" {
				return fmt.Errorf("%s.accounts lists codex account %q: %s", at, name, errCodexFailover)
			}
			if a.Harness != harness {
				return fmt.Errorf("%s.accounts: account %q is for harness %q but the scope runs %q", at, name, a.Harness, harness)
			}
		}
		primary := accounts[f.Accounts[0]]
		if !primary.MeteredOrDefault() {
			return fmt.Errorf("%s.accounts: the first account %q is not metered (metered: false), so it sends no reading to trigger on; list a metered account first", at, primary.Name)
		}
		if !failoverReadingProducers[primary.Harness] {
			return fmt.Errorf("%s.accounts: the primary account %q is for harness %q, which sends no account reading, so the policy could never trigger", at, primary.Name, primary.Harness)
		}
		if f.Action == FailoverActionSwapTeam {
			if f.Mirror == f.Team {
				return fmt.Errorf("%s.mirror %q must be a team other than the scope team", at, f.Mirror)
			}
			if _, ok := teams[f.Mirror]; !ok {
				return fmt.Errorf("%s.mirror %q is not a team of this manifest", at, f.Mirror)
			}
		}
		// An enabled relogin policy shifts every role in its scope, so each
		// one needs a handoff unless the policy says otherwise.
		if f.Enabled && f.Mode == FailoverModeEnabled && f.Action == FailoverActionRelogin && !f.AllowNoHandoff {
			for _, r := range team.Roles {
				if len(f.Roles) > 0 && !slices.Contains(f.Roles, r.Name) {
					continue
				}
				if r.Shift == nil || r.Shift.Handoff == "" {
					return fmt.Errorf("%s: role %q declares no handoff, and an enabled relogin policy would shift it without one; give it shift.handoff, or set allow_no_handoff: true", at, r.Name)
				}
			}
		}
		for _, prev := range resolved {
			if failoverScopesOverlap(prev, f) {
				return fmt.Errorf("%s.scope overlaps policy %q: one role may be moved by one policy only", at, prev.Name)
			}
		}
		resolved = append(resolved, f)
	}
	return nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cloneFailover(f *Failover) Failover {
	out := *f
	out.Roles = slices.Clone(f.Roles)
	out.Accounts = slices.Clone(f.Accounts)
	return out
}

// PutFailover stores a policy, replacing one of the same workspace and name. A
// replaced policy keeps its creation time, and keeps its stored source when the
// new one carries none.
func (s *Store) PutFailover(f *Failover) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putFailoverLocked(f)
}

func (s *Store) putFailoverLocked(f *Failover) error {
	c := cloneFailover(f)
	if held, ok := s.failovers[c.Key()]; ok {
		c.CreatedAt = held.CreatedAt
		if c.Source == "" {
			c.Source = held.Source
		}
	}
	if err := s.persistPut(bucketFailovers, c.Key(), c); err != nil {
		return err
	}
	s.failovers[c.Key()] = &c
	return nil
}

// ListFailovers returns snapshots of the stored policies, sorted by key.
func (s *Store) ListFailovers() []Failover {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Failover, 0, len(s.failovers))
	for _, f := range s.failovers {
		out = append(out, cloneFailover(f))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// ApplyFailovers stores the policies an apply of manifest source `source`
// declares and disables the ones that source omitted, in one critical section
// of the store. It refuses, before writing anything, a policy name another
// source declares while that policy is enabled, and a policy over the scope of
// another source's enabled policy (director ruling 01M99DQVHE). Check and writes
// share one lock hold, so two applies from different sources cannot both pass
// the check and then both write.
//
// A stored policy that is disabled holds neither its name nor its scope. A
// stored policy of the same source is replaced or disabled by this apply, so it
// never conflicts with it. An apply that carries no source, and a stored policy
// that carries none, cannot be told from another source and never conflict.
func (s *Store) ApplyFailovers(workspace, source string, incoming []Failover, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkFailoverSourcesLocked(workspace, source, incoming); err != nil {
		return err
	}
	if s.afterFailoverCheck != nil {
		s.afterFailoverCheck()
	}
	named := make(map[string]bool, len(incoming))
	for i := range incoming {
		incoming[i].CreatedAt = now
		if err := s.putFailoverLocked(&incoming[i]); err != nil {
			return fmt.Errorf("apply failover %s: %w", incoming[i].Name, err)
		}
		named[incoming[i].Name] = true
	}
	if err := s.disableOmittedFailoversLocked(workspace, source, named); err != nil {
		return fmt.Errorf("apply failovers: %w", err)
	}
	return nil
}

func (s *Store) checkFailoverSourcesLocked(workspace, source string, incoming []Failover) error {
	if source == "" {
		return nil
	}
	for _, f := range incoming {
		for _, held := range s.failovers {
			if held.Workspace != workspace || !held.Enabled || held.Source == "" || held.Source == source {
				continue
			}
			if held.Name == f.Name {
				return fmt.Errorf("apply failovers: policy %q is already declared by %s", f.Name, held.Source)
			}
			if failoverScopesOverlap(f, *held) {
				return fmt.Errorf("apply failovers: policy %q has a scope that overlaps policy %q of %s: one role may be moved by one policy only", f.Name, held.Name, held.Source)
			}
		}
	}
	return nil
}

// DisableOmittedFailovers stores as disabled every policy of workspace ws that
// source declared before and the latest apply from it did not name. The policy
// stays listed with its settings and creation time, holds no scope, and is
// enabled again by an apply that names it. Policies of other sources and of
// other workspaces are not touched; an empty source sweeps only the policies
// that carry no source.
func (s *Store) DisableOmittedFailovers(ws, source string, named map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disableOmittedFailoversLocked(ws, source, named)
}

func (s *Store) disableOmittedFailoversLocked(ws, source string, named map[string]bool) error {
	for _, held := range s.failovers {
		if held.Workspace != ws || held.Source != source || named[held.Name] || !held.Enabled {
			continue
		}
		c := cloneFailover(held)
		c.Enabled = false
		if err := s.persistPut(bucketFailovers, c.Key(), c); err != nil {
			return err
		}
		s.failovers[c.Key()] = &c
	}
	return nil
}
