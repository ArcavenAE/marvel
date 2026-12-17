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
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "AWS_SECRET_ACCESS_KEY", "OPENAI_API_KEY", "VENDOR_SESSION_TOKEN"} {
		refusedEnv(t, "yaml "+key, roleEnvYAML(key, secretSentinel), "crew", "worker", key)
		refusedEnv(t, "toml "+key, roleEnvTOML(key, secretSentinel), "crew", "worker", key)
	}
}

// An account's env is stored too, and is merged into a seat on failover.
func TestApplyRefusesALiteralBearerInAccountEnv(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
		refusedEnv(t, key, accountEnvTOML(key, secretSentinel), `account "spare"`, key)
	}
}

// An exactly empty value pins a competing key off and puts nothing at rest, and
// a helper pointer is not a credential. A value of only whitespace is refused.
func TestApplyKeepsAnEmptyBearerValueAndHelperPointers(t *testing.T) {
	t.Parallel()
	for label, manifest := range map[string][]byte{
		"empty role":    roleEnvTOML("ANTHROPIC_API_KEY", ""),
		"empty account": accountEnvTOML("ANTHROPIC_API_KEY", ""),
		"helper":        roleEnvTOML("MARVEL_BACKEND_API_KEY_HELPER", "/usr/local/bin/helper"),
	} {
		if _, err := ParseManifestBytes(manifest); err != nil {
			t.Errorf("%s: refused: %v", label, err)
		}
	}
	refusedEnv(t, "whitespace role", roleEnvTOML("ANTHROPIC_API_KEY", "  "), "ANTHROPIC_API_KEY")
	refusedEnv(t, "whitespace account", accountEnvTOML("ANTHROPIC_API_KEY", " "), "ANTHROPIC_API_KEY")
}
