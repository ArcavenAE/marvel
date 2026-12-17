package api

import (
	"path/filepath"
	"strings"
	"testing"
)

// Declared accounts (I-690 AL4): the manifest's accounts section is parsed,
// validated, stored cluster-wide by name, and kept through a restart.

const accountsHead = "workspace:\n  name: demo\n"

func parseAccounts(t *testing.T, body string) (*Manifest, error) {
	t.Helper()
	return ParseManifestBytes([]byte(accountsHead + body))
}

func TestTheAccountsSectionParsesFromYAML(t *testing.T) {
	t.Parallel()
	m, err := parseAccounts(t, `accounts:
- name: skippy-ultra
  harness: claude
  env:
    CLAUDE_CONFIG_DIR: /logins/skippy
- name: enterprise
  harness: claude
  metered: false
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(m.Accounts) != 2 {
		t.Fatalf("accounts = %+v, want two", m.Accounts)
	}
	a, b := m.Accounts[0], m.Accounts[1]
	if a.Name != "skippy-ultra" || a.Harness != "claude" || a.Env["CLAUDE_CONFIG_DIR"] != "/logins/skippy" {
		t.Errorf("first = %+v", a)
	}
	if !a.MeteredOrDefault() {
		t.Error("an account with no metered key must be metered")
	}
	if b.MeteredOrDefault() {
		t.Error("metered: false must read false")
	}
}

func TestTheAccountsSectionParsesFromTOML(t *testing.T) {
	t.Parallel()
	m, err := ParseManifestBytes([]byte(`
[workspace]
name = "demo"

[[account]]
name = "skippy-ultra"
harness = "claude"
[account.env]
CLAUDE_CONFIG_DIR = "/logins/skippy"
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(m.Accounts) != 1 || m.Accounts[0].Name != "skippy-ultra" || m.Accounts[0].Env["CLAUDE_CONFIG_DIR"] != "/logins/skippy" {
		t.Fatalf("accounts = %+v", m.Accounts)
	}
	if !m.Accounts[0].MeteredOrDefault() {
		t.Error("an account with no metered key must be metered")
	}
}

// Each rule refuses its bad case, and the error names the rule.
func TestTheAccountsSectionRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{"no name", "accounts:\n- harness: claude\n", "name"},
		{"name not addressable", "accounts:\n- name: Skippy Ultra\n  harness: claude\n", "name"},
		{"duplicate name", "accounts:\n- name: a\n  harness: claude\n- name: a\n  harness: codex\n", "duplicate"},
		{"no harness", "accounts:\n- name: a\n", "harness"},
		{"unknown harness", "accounts:\n- name: a\n  harness: notaharness\n", "harness"},
		{"empty env key", "accounts:\n- name: a\n  harness: claude\n  env:\n    \"\": /x\n", "env"},
	} {
		_, err := parseAccounts(t, tc.body)
		if err == nil {
			t.Errorf("%s: parsed, want a refusal", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not name %q", tc.name, err, tc.want)
		}
	}
}

func accountsManifest(t *testing.T, body string) *Manifest {
	t.Helper()
	m, err := parseAccounts(t, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return m
}

func TestApplyStoresTheDeclaredAccounts(t *testing.T) {
	t.Parallel()
	s := NewStore()
	m := accountsManifest(t, "accounts:\n- name: skippy-ultra\n  harness: claude\n  env:\n    CLAUDE_CONFIG_DIR: /logins/skippy\n- name: enterprise\n  harness: claude\n  metered: false\n")
	if err := m.Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got := s.ListAccounts()
	if len(got) != 2 || got[0].Name != "enterprise" || got[1].Name != "skippy-ultra" {
		t.Fatalf("accounts = %+v, want enterprise then skippy-ultra", got)
	}
	if got[0].Metered || !got[1].Metered {
		t.Errorf("metered = %v, %v; want false then the default true", got[0].Metered, got[1].Metered)
	}
	if got[1].Env["CLAUDE_CONFIG_DIR"] != "/logins/skippy" || got[1].Harness != "claude" || got[1].CreatedAt.IsZero() {
		t.Errorf("skippy-ultra = %+v", got[1])
	}
}

// A later apply of the same name updates it. An apply that omits an account
// leaves it stored: this change has no delete path (a Known limit).
func TestApplyUpdatesADeclaredAccountAndLeavesOmittedOnesStored(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := accountsManifest(t, "accounts:\n- name: a\n  harness: claude\n- name: b\n  harness: codex\n").Apply(s); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if err := accountsManifest(t, "accounts:\n- name: a\n  harness: claude\n  metered: false\n  env:\n    CLAUDE_CONFIG_DIR: /x\n").Apply(s); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	got := s.ListAccounts()
	if len(got) != 2 {
		t.Fatalf("accounts = %+v, want a and b", got)
	}
	if got[0].Name != "a" || got[0].Metered || got[0].Env["CLAUDE_CONFIG_DIR"] != "/x" {
		t.Errorf("a was not updated: %+v", got[0])
	}
	if got[1].Name != "b" {
		t.Errorf("b was dropped: %+v", got)
	}
	if got[0].CreatedAt.IsZero() {
		t.Error("an update lost the creation time")
	}
}

// Control: passes before the change and must keep passing.
func TestAManifestWithNoAccountsStoresNone(t *testing.T) {
	t.Parallel()
	s := NewStore()
	m, err := ParseManifestBytes([]byte(accountsHead))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatal(err)
	}
	if got := s.ListAccounts(); len(got) != 0 {
		t.Fatalf("accounts = %+v, want none", got)
	}
}

func TestAListedAccountIsASnapshot(t *testing.T) {
	t.Parallel()
	s := NewStore()
	if err := accountsManifest(t, "accounts:\n- name: a\n  harness: claude\n  env:\n    CLAUDE_CONFIG_DIR: /x\n").Apply(s); err != nil {
		t.Fatal(err)
	}
	got := s.ListAccounts()
	if len(got) != 1 {
		t.Fatalf("accounts = %+v, want one", got)
	}
	got[0].Env["CLAUDE_CONFIG_DIR"] = "/changed"
	if again := s.ListAccounts(); again[0].Env["CLAUDE_CONFIG_DIR"] != "/x" {
		t.Fatalf("a change to a listed account reached the store: %+v", again[0])
	}
}

func TestDeclaredAccountsSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatalf("OpenBolt: %v", err)
	}
	if err := accountsManifest(t, "accounts:\n- name: skippy-ultra\n  harness: claude\n  metered: false\n  env:\n    CLAUDE_CONFIG_DIR: /logins/skippy\n").Apply(s1); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := s1.CloseBolt(); err != nil {
		t.Fatalf("CloseBolt: %v", err)
	}
	s2 := NewStore()
	if err := s2.OpenBolt(path); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = s2.CloseBolt() })
	got := s2.ListAccounts()
	if len(got) != 1 || got[0].Name != "skippy-ultra" || got[0].Metered || got[0].Env["CLAUDE_CONFIG_DIR"] != "/logins/skippy" {
		t.Fatalf("accounts after a restart = %+v", got)
	}
}

// The key a declared account has is the key a seat on the same login has, so
// the two are one account in every view.
func TestADeclaredAccountHasTheKeyOfASeatOnTheSameLogin(t *testing.T) {
	t.Parallel()
	seat := func(env map[string]string) Session {
		return Session{Runtime: Runtime{Name: "claude", Env: env}, BackendResolved: BackendDefaultName, BackendCredentialSource: BackendCredentialAmbient}
	}
	for _, tc := range []struct {
		name string
		acct Account
		seat Session
	}{
		{"named config dir", Account{Name: "a", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/skippy"}}, seat(map[string]string{"CLAUDE_CONFIG_DIR": "/logins/skippy"})},
		{"ambient login", Account{Name: "e", Harness: "claude"}, seat(nil)},
		{"path spelled with a dot segment", Account{Name: "a", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/./skippy"}}, seat(map[string]string{"CLAUDE_CONFIG_DIR": "/logins/skippy"})},
	} {
		if got, want := tc.acct.AccountKey(), AccountKeyOf(tc.seat); got != want {
			t.Errorf("%s: key = %+v, want %+v", tc.name, got, want)
		}
	}
	if (Account{Name: "a", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/x"}}).AccountKey() ==
		(Account{Name: "b", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/y"}}).AccountKey() {
		t.Error("two logins share a key")
	}
}

// A spawned seat carries a credential source: the manager stamps one on every
// session, "ambient" when the role declares none. The declared account on the
// same login must still have that seat's key.
func TestADeclaredAccountHasTheKeyOfASpawnStampedSeat(t *testing.T) {
	t.Parallel()
	stamped := ResolveBackendCredentialSource(BackendOverlay{})
	claude := Session{
		Runtime:                 Runtime{Name: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/skippy"}},
		BackendResolved:         BackendDefaultName,
		BackendCredentialSource: stamped,
	}
	// A codex seat's login is the home its private home links from.
	codex := Session{
		Runtime:                 Runtime{Name: "codex"},
		BackendResolved:         BackendDefaultName,
		BackendCredentialSource: stamped,
		AccountHome:             "/logins/cx",
	}
	for _, tc := range []struct {
		name string
		acct Account
		seat Session
	}{
		{"claude", Account{Name: "a", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/skippy"}}, claude},
		{"codex", Account{Name: "c", Harness: "codex", Env: map[string]string{"CODEX_HOME": "/logins/cx"}}, codex},
	} {
		if got, want := tc.acct.AccountKey(), AccountKeyOf(tc.seat); got != want {
			t.Errorf("%s: declared account key = %+v, want the spawned seat's key %+v", tc.name, got, want)
		}
	}
}
