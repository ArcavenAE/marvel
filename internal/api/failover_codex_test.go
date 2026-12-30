package api

import (
	"strings"
	"testing"
)

// Codex failover is not designed yet (aae-orc-fzkmh). A policy that scopes a
// codex role or lists a codex account is refused at validation, and the error
// says so. A declared codex account that no policy names stays valid (director
// ruling 01M99MJPSZ, 2026-12-08).

const codexFailoverBase = `workspace:
  name: demo
accounts:
- name: ultra-a
  harness: claude
  env:
    CLAUDE_CONFIG_DIR: /logins/ultra-a
- name: ultra-b
  harness: claude
  env:
    CLAUDE_CONFIG_DIR: /logins/ultra-b
- name: codex-a
  harness: codex
  env:
    CODEX_HOME: /logins/codex-a
- name: codex-b
  harness: codex
  env:
    CODEX_HOME: /logins/codex-b
teams:
- name: claude-team
  roles:
  - name: worker
    replicas: 0
    runtime: {image: claude, command: sleep}
- name: codex-team
  roles:
  - name: coder
    replicas: 0
    runtime: {image: codex, command: sleep}
- name: mixed-team
  roles:
  - name: worker
    replicas: 0
    runtime: {image: claude, command: sleep}
  - name: coder
    replicas: 0
    runtime: {image: codex, command: sleep}
`

func parseCodexFailovers(failovers string) (*Manifest, error) {
	return ParseManifestBytes([]byte(codexFailoverBase + failovers))
}

func TestAPolicyNamingACodexRoleOrAccountIsRefusedAndSaysCodexIsNotDesigned(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"scope is a codex team", "failovers:\n- name: p\n  scope: {team: codex-team}\n  accounts: [codex-a, codex-b]\n  action: relogin\n"},
		{"scope narrows to a codex role", "failovers:\n- name: p\n  scope: {team: mixed-team, roles: [coder]}\n  accounts: [codex-a, codex-b]\n  action: relogin\n"},
		{"scope is a team that has a codex role", "failovers:\n- name: p\n  scope: {team: mixed-team}\n  accounts: [ultra-a, ultra-b]\n  action: relogin\n"},
		{"a codex team lists claude accounts", "failovers:\n- name: p\n  scope: {team: codex-team}\n  accounts: [ultra-a, ultra-b]\n  action: relogin\n"},
		{"a claude scope lists a codex account", "failovers:\n- name: p\n  scope: {team: claude-team}\n  accounts: [ultra-a, codex-a]\n  action: relogin\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseCodexFailovers(tc.body)
			if err == nil {
				t.Fatal("parsed, want a refusal")
			}
			for _, want := range []string{"codex", "aae-orc-fzkmh"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not say %q", err, want)
				}
			}
		})
	}
}

// The refusal is for a policy, not for the accounts section: a codex account
// that declares its login with CODEX_HOME stays valid when no policy names it.
func TestADeclaredCodexAccountNoPolicyNamesIsAccepted(t *testing.T) {
	t.Parallel()
	if _, err := parseCodexFailovers(""); err != nil {
		t.Errorf("a manifest with codex accounts and no policy was refused: %v", err)
	}
	if _, err := parseCodexFailovers("failovers:\n- name: p\n  scope: {team: claude-team}\n  accounts: [ultra-a, ultra-b]\n  action: relogin\n"); err != nil {
		t.Errorf("a claude-only policy beside codex accounts was refused: %v", err)
	}
}
