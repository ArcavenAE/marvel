package api

import "time"

// Declared accounts (I-690 AL4; docs/design/account-failover-policy.md
// section 2). This file holds the declarations only: no behavior yet.

// ManifestAccount is one entry of the manifest's accounts section: a login the
// cluster knows by name. Metered is a pointer so an absent key (the default,
// true) differs from false.
type ManifestAccount struct {
	Name    string            `toml:"name"              yaml:"name"`
	Harness string            `toml:"harness"           yaml:"harness"`
	Env     map[string]string `toml:"env,omitempty"     yaml:"env,omitempty"`
	Metered *bool             `toml:"metered,omitempty" yaml:"metered,omitempty"`
}

// MeteredOrDefault is the declared metered value, true when the key was absent.
func (a ManifestAccount) MeteredOrDefault() bool { return false }

// Account is a stored declared account. It is cluster-wide: the name is unique
// in the cluster, not in a workspace.
type Account struct {
	Name      string            `json:"name"`
	Harness   string            `json:"harness"`
	Env       map[string]string `json:"env,omitempty"`
	Metered   bool              `json:"metered"`
	CreatedAt time.Time         `json:"created_at"`
}

// AccountKey is the key the readings and the seats use for this login.
func (a Account) AccountKey() AccountKey { return AccountKey{} }

// PutAccount stores an account, replacing one of the same name.
func (s *Store) PutAccount(a *Account) error { return nil }

// ListAccounts returns snapshots of the stored accounts, sorted by name.
func (s *Store) ListAccounts() []Account { return nil }
