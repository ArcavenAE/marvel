package api

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"
)

// Declared accounts (I-690 AL4; docs/design/account-failover-policy.md
// section 2). The manifest's accounts section names the logins a cluster knows
// about, so an account is in view before any seat runs on it. Nothing acts on
// them: no policy reads them, and marvel holds no credential, only the path or
// env value that puts a seat on the login (ADR-009).

// ManifestAccount is one entry of the manifest's accounts section: a login the
// cluster knows by name. Metered is a pointer so an absent key (the default,
// true) differs from false.
type ManifestAccount struct {
	Name    string                  `toml:"name"              yaml:"name"`
	Harness string                  `toml:"harness"           yaml:"harness"`
	Env     map[string]string       `toml:"env,omitempty"     yaml:"env,omitempty"`
	Metered *bool                   `toml:"metered,omitempty" yaml:"metered,omitempty"`
	Windows []ManifestAccountWindow `toml:"window,omitempty" yaml:"windows,omitempty"`
}

// MeteredOrDefault is the declared metered value, true when the key was absent.
func (a ManifestAccount) MeteredOrDefault() bool { return a.Metered == nil || *a.Metered }

// Account is a stored declared account. It is cluster-wide: the name is unique
// in the cluster, not in a workspace.
type Account struct {
	Name      string            `json:"name"`
	Harness   string            `json:"harness"`
	Env       map[string]string `json:"env,omitempty"`
	Metered   bool              `json:"metered"`
	Windows   []AccountSchedule `json:"windows,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

// accountHarnesses are the harness names an account may be declared for: the
// registered harness runtimes, whose seats spend against an account.
var accountHarnesses = map[string]bool{"claude": true, "codex": true, "opencode": true, "forestage": true}

// configHomeEnv is the env value that puts a seat of a harness on a login, for
// the two harnesses whose login home marvel can read from an env key. Another
// harness has the ambient login.
var configHomeEnv = map[string]string{"claude": "CLAUDE_CONFIG_DIR", "codex": "CODEX_HOME"}

// AccountKey is the key the readings and the seats use for this login, so a
// declared account and a seat on the same login are one account in every view.
// It is derived the way AccountKeyOf derives it for a seat: the default
// backend, no credential source, and the config home the env names, spelled
// one way.
func (a Account) AccountKey() AccountKey {
	key := AccountKey{Harness: a.Harness, Backend: BackendDefaultName}
	if name, ok := configHomeEnv[a.Harness]; ok {
		key.ConfigHome = canonicalConfigDir(a.Harness, a.Env[name])
	}
	return key
}

func cloneAccount(a *Account) Account {
	out := *a
	out.Env = maps.Clone(a.Env)
	out.Windows = slices.Clone(a.Windows)
	return out
}

// PutAccount stores an account, replacing one of the same name. A replaced
// account keeps its creation time.
func (s *Store) PutAccount(a *Account) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := cloneAccount(a)
	if held, ok := s.accounts[c.Name]; ok {
		c.CreatedAt = held.CreatedAt
	}
	if err := s.persistPut(bucketAccounts, c.Name, c); err != nil {
		return err
	}
	s.accounts[c.Name] = &c
	return nil
}

// ListAccounts returns snapshots of the stored accounts, sorted by name.
func (s *Store) ListAccounts() []Account {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Account, 0, len(s.accounts))
	for _, a := range s.accounts {
		out = append(out, cloneAccount(a))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// adapterOwnedEnv are the keys a harness adapter sets itself, over whatever a
// role declares: codex sets CODEX_HOME from the seat's private home, goose sets
// its home, posture, telemetry and context-limit variables and a TMPDIR, opencode
// sets the three XDG data, cache and state homes, and codex's seat stamp sets
// OTEL_RESOURCE_ATTRIBUTES. An account's env is laid over a seat at an override,
// so it may not name one, or the account's value would replace the adapter's.
// api cannot read the runtime package, so the list is kept here, and
// internal/runtime's TestAdapterOwnedEnvCoversWhatTheAdaptersSet fails when
// codex, goose or opencode sets a key over the base env that this list lacks.
var adapterOwnedEnv = []string{
	"CODEX_HOME", "OTEL_RESOURCE_ATTRIBUTES",
	"GOOSE_PATH_ROOT", "GOOSE_MODE", "GOOSE_TELEMETRY_ENABLED", "GOOSE_DISABLE_SESSION_NAMING", "GOOSE_CONTEXT_LIMIT", "OTEL_SDK_DISABLED", "TMPDIR",
	"XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
}

// AdapterOwnedEnv reports whether k is a key an adapter sets itself
// (adapterOwnedEnv).
func AdapterOwnedEnv(k string) bool {
	return slices.Contains(adapterOwnedEnv, k)
}

// validateAccounts checks the accounts section. The rules are structural, so
// they may refuse an apply: a name in the address class and unique, a harness
// marvel knows, and env keys that name something. Whether an env value is a
// real login is not something marvel can see without reading a credential.
func validateAccounts(accounts []ManifestAccount) error {
	seen := make(map[string]bool, len(accounts))
	for i, a := range accounts {
		if a.Name == "" {
			return fmt.Errorf("parse manifest: account[%d].name is required", i)
		}
		if err := ValidateName("account", a.Name); err != nil {
			return fmt.Errorf("parse manifest: account[%d]: %w", i, err)
		}
		if seen[a.Name] {
			return fmt.Errorf("parse manifest: account[%d].name %q is duplicated", i, a.Name)
		}
		seen[a.Name] = true
		if a.Harness == "" {
			return fmt.Errorf("parse manifest: account[%d].harness is required", i)
		}
		if !accountHarnesses[a.Harness] {
			return fmt.Errorf("parse manifest: account[%d].harness %q is not a harness marvel runs (claude, codex, forestage, opencode)", i, a.Harness)
		}
		if err := validateAccountWindows(i, a.Windows); err != nil {
			return err
		}
		for k := range a.Env {
			if k == "" {
				return fmt.Errorf("parse manifest: account[%d].env has an empty key", i)
			}
			if AdapterOwnedEnv(k) {
				return fmt.Errorf("parse manifest: account[%d].env %q is set by the harness adapter and may not be declared on an account", i, k)
			}
		}
	}
	return nil
}

// ManifestAccountWindow is a window of a declared account whose reset marvel
// computes with no reading (I-690 AL10): a fixed calendar boundary in UTC.
// Duration is "month" (00:00 UTC on the 1st) or "day" (00:00 UTC). Kind is
// "fixed" when given: a rolling window resets a length after use began, which
// marvel cannot know without a reading, so it has no schedule. Unit is a label
// for the figure a reader of the window will bring ("usd").
type ManifestAccountWindow struct {
	Name     string `toml:"name"               yaml:"name"`
	Kind     string `toml:"kind,omitempty"     yaml:"kind,omitempty"`
	Duration string `toml:"duration"           yaml:"duration"`
	Unit     string `toml:"unit,omitempty"     yaml:"unit,omitempty"`
}

// AccountSchedule is a stored scheduled window.
type AccountSchedule = ManifestAccountWindow

// ScheduledReset answers for a fixed calendar duration, on the UTC clock: the
// next reset after now and the latest reset at or before it. now is read in
// UTC whatever its zone. The durations are "month" and "day".
func ScheduledReset(duration string, now time.Time) (next, last time.Time, err error) {
	u := now.UTC()
	switch duration {
	case "month":
		last = time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
		next = last.AddDate(0, 1, 0)
	case "day":
		last = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		next = last.AddDate(0, 0, 1)
	default:
		return time.Time{}, time.Time{}, fmt.Errorf("duration %q has no schedule (month or day)", duration)
	}
	return next, last, nil
}

// validateAccountWindows checks one account's scheduled windows.
func validateAccountWindows(i int, windows []ManifestAccountWindow) error {
	seen := make(map[string]bool, len(windows))
	for j, w := range windows {
		at := fmt.Sprintf("parse manifest: account[%d].window[%d]", i, j)
		if w.Name == "" {
			return fmt.Errorf("%s.name is required", at)
		}
		if seen[w.Name] {
			return fmt.Errorf("%s.name %q is duplicated", at, w.Name)
		}
		seen[w.Name] = true
		if w.Kind != "" && w.Kind != KindFixed {
			return fmt.Errorf("%s.kind %q has no schedule: only a fixed window resets with no reading", at, w.Kind)
		}
		if _, _, err := ScheduledReset(w.Duration, time.Unix(0, 0)); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}
	return nil
}
