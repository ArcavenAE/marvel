package api

import (
	"fmt"
	"strings"
	"testing"
)

func roleEnvYAML(key, value string) []byte {
	return []byte(fmt.Sprintf("workspace:\n  name: ws\nteams:\n  - name: crew\n    roles:\n      - name: worker\n        replicas: 1\n        runtime:\n          image: claude\n          command: claude\n          env:\n            %s: %q\n", key, value))
}

func roleEnvTOML(key, value string) []byte {
	return []byte(fmt.Sprintf("[workspace]\nname = \"ws\"\n[[team]]\nname = \"crew\"\n[[team.role]]\nname = \"worker\"\nreplicas = 1\n[team.role.runtime]\nimage = \"claude\"\ncommand = \"claude\"\n[team.role.runtime.env]\n%s = %q\n", key, value))
}

func accountEnvTOML(key, value string) []byte {
	return append(roleEnvTOML("EDITOR", "vi"), []byte(fmt.Sprintf("[[account]]\nname = \"spare\"\nharness = \"claude\"\n[account.env]\n%s = %q\n", key, value))...)
}

// refusedEnv asserts the manifest is refused, naming every want and never the
// value.
func refusedEnv(t *testing.T, label string, manifest []byte, want ...string) {
	t.Helper()
	_, err := ParseManifestBytes(manifest)
	if err == nil {
		t.Errorf("%s: accepted, want a refusal", label)
		return
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%s: error lacks %q: %v", label, w, err)
		}
	}
	if strings.Contains(err.Error(), secretSentinel) {
		t.Errorf("%s: error carries the value", label)
	}
}

// A literal credential in a role's env would be stored with the team, so apply
// refuses it by key name, listed names and suffixes alike.
func TestApplyRefusesALiteralBearerInRoleEnv(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "AWS_SECRET_ACCESS_KEY", "OPENAI_API_KEY", "VENDOR_SESSION_TOKEN", "CODEX_ACCESS_TOKEN"} {
		refusedEnv(t, "yaml "+key, roleEnvYAML(key, secretSentinel), "crew", "worker", key)
		refusedEnv(t, "toml "+key, roleEnvTOML(key, secretSentinel), "crew", "worker", key)
	}
}

// An account's env is stored too, and is merged into a seat on failover.
func TestApplyRefusesALiteralBearerInAccountEnv(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CODEX_ACCESS_TOKEN"} {
		refusedEnv(t, key, accountEnvTOML(key, secretSentinel), `account "spare"`, key)
	}
}

// Launch drops a bearer key by its name whatever its value, and a backend
// overlay refuses it, so an empty value pins nothing off and is refused too. A
// helper pointer is not a credential.
func TestApplyRefusesAnEmptyBearerValueAndKeepsHelperPointers(t *testing.T) {
	t.Parallel()
	if _, err := ParseManifestBytes(roleEnvTOML("MARVEL_BACKEND_API_KEY_HELPER", "/usr/local/bin/helper")); err != nil {
		t.Errorf("helper: refused: %v", err)
	}
	for _, value := range []string{"", "  "} {
		refusedEnv(t, fmt.Sprintf("role %q", value), roleEnvTOML("ANTHROPIC_API_KEY", value), "ANTHROPIC_API_KEY")
		refusedEnv(t, fmt.Sprintf("account %q", value), accountEnvTOML("ANTHROPIC_API_KEY", value), "ANTHROPIC_API_KEY")
	}
}

// A codex account names its login home in env, which is a path and not a
// credential.
func TestApplyAcceptsCodexHomeInAccountEnv(t *testing.T) {
	t.Parallel()
	if _, err := ParseManifestBytes(accountEnvTOML("CODEX_HOME", "/logins/cx")); err != nil {
		t.Errorf("CODEX_HOME refused: %v", err)
	}
}
