package api

import (
	"fmt"
	"strings"
	"testing"
)

// secretSentinel stands for a literal credential. It must never reach an error.
const secretSentinel = "SENTINEL-not-a-real-token"

// codexArgForms are the ways codex takes a config override on its command line.
var codexArgForms = map[string]func(kv string) []string{
	"-c k=v":       func(kv string) []string { return []string{"-c", kv} },
	"--config k=v": func(kv string) []string { return []string{"--config", kv} },
	"--config=k=v": func(kv string) []string { return []string{"--config=" + kv} },
	"-ck=v":        func(kv string) []string { return []string{"-c" + kv} },
	"-c=k=v":       func(kv string) []string { return []string{"-c=" + kv} },
}

func codexManifest(command string, args []string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "workspace:\n  name: ws\nteams:\n  - name: crew\n    roles:\n      - name: worker\n        replicas: 1\n        runtime:\n          image: codex\n          command: %q\n", command)
	if len(args) > 0 {
		b.WriteString("          args:\n")
		for _, a := range args {
			fmt.Fprintf(&b, "            - %q\n", a)
		}
	}
	return []byte(b.String())
}

// A codex config key that carries a literal secret is refused at apply, in
// every argument form. The error names the key and never the value.
func TestApplyRefusesSecretBearingCodexConfigArgs(t *testing.T) {
	t.Parallel()
	shapes := []struct{ kv, key string }{
		{"model_providers.x.experimental_bearer_token=" + secretSentinel, "model_providers.x.experimental_bearer_token"},
		{"mcp_servers.x.bearer_token=" + secretSentinel, "mcp_servers.x.bearer_token"},
		{"mcp_servers.x.env.TOKEN=" + secretSentinel, "mcp_servers.x.env"},
		{`mcp_servers.x.env={TOKEN="` + secretSentinel + `"}`, "mcp_servers.x.env"},
		{"model_providers.x.http_headers.Authorization=" + secretSentinel, "model_providers.x.http_headers"},
		{`model_providers.x.query_params={key="` + secretSentinel + `"}`, "model_providers.x.query_params"},
		{"features.multi_agent_v2.message_board_remote.bearer_token=" + secretSentinel, "features.multi_agent_v2.message_board_remote.bearer_token"},
		// An inline table carries the refused key below the one on the left.
		{`mcp_servers.x={command="srv",env={TOKEN="` + secretSentinel + `"}}`, "mcp_servers.x.env"},
		{`model_providers={x={experimental_bearer_token="` + secretSentinel + `"}}`, "model_providers.x.experimental_bearer_token"},
	}
	for form, args := range codexArgForms {
		for _, s := range shapes {
			_, err := ParseManifestBytes(codexManifest("codex", args(s.kv)))
			if err == nil {
				t.Errorf("%s %s: accepted, want a refusal", form, s.key)
				continue
			}
			if !strings.Contains(err.Error(), s.key) {
				t.Errorf("%s %s: error does not name the key: %v", form, s.key, err)
			}
			if strings.Contains(err.Error(), secretSentinel) {
				t.Errorf("%s %s: error carries the value", form, s.key)
			}
		}
	}
}

// Args written inside the command word are the same args.
func TestApplyRefusesSecretBearingArgsInTheCommand(t *testing.T) {
	t.Parallel()
	_, err := ParseManifestBytes(codexManifest("codex -c mcp_servers.x.bearer_token="+secretSentinel, nil))
	if err == nil {
		t.Fatal("a secret-bearing key in the command was accepted, want a refusal")
	}
	if strings.Contains(err.Error(), secretSentinel) {
		t.Error("error carries the value")
	}
}

// Keys that name a variable or a helper, not a secret, stay allowed.
func TestApplyAllowsCodexConfigArgsThatCarryNoSecret(t *testing.T) {
	t.Parallel()
	for _, kv := range []string{
		"model=o3",
		"model_providers.x.env_key=OPENAI_API_KEY",
		`model_providers.x.env_http_headers={X="VAR"}`,
		"mcp_servers.x.bearer_token_env_var=VAR",
		`mcp_servers.x.env_vars=["A"]`,
		"model_providers.x.auth.command=helper",
		"shell_environment_policy.set.FOO=bar",
		`model_providers.x={name="n",env_key="OPENAI_API_KEY"}`,
	} {
		if _, err := ParseManifestBytes(codexManifest("codex", []string{"-c", kv})); err != nil {
			t.Errorf("%s: refused: %v", kv, err)
		}
	}
}

// shell_environment_policy.set puts literal values into the seat's environment,
// so it is refused like the other secret-bearing keys, with or without a profile.
func TestApplyRefusesShellEnvironmentPolicySet(t *testing.T) {
	t.Parallel()
	shapes := []struct{ kv, key string }{
		{"shell_environment_policy.set.NAME=" + secretSentinel, "shell_environment_policy.set"},
		{`shell_environment_policy.set={NAME="` + secretSentinel + `"}`, "shell_environment_policy.set"},
		{`shell_environment_policy={set={NAME="` + secretSentinel + `"}}`, "shell_environment_policy.set"},
		{"profiles.p.shell_environment_policy.set.NAME=" + secretSentinel, "profiles.p.shell_environment_policy.set"},
		{`profiles.p={shell_environment_policy={set={NAME="` + secretSentinel + `"}}}`, "profiles.p.shell_environment_policy.set"},
	}
	for form, args := range codexArgForms {
		for _, s := range shapes {
			_, err := ParseManifestBytes(codexManifest("codex", args(s.kv)))
			if err == nil {
				t.Errorf("%s %s: accepted, want a refusal", form, s.key)
				continue
			}
			if !strings.Contains(err.Error(), s.key) {
				t.Errorf("%s %s: error does not name the key: %v", form, s.key, err)
			}
			if strings.Contains(err.Error(), secretSentinel) {
				t.Errorf("%s %s: error carries the value", form, s.key)
			}
		}
	}
}

// A network proxy credential's env is a list of variable names (openai/codex
// 03c1097d, CredentialProviderConfig), so that exact path is allowed. The same
// segment anywhere else, or a table under it, is still refused.
func TestApplyAllowsOnlyTheCredentialProviderEnvList(t *testing.T) {
	t.Parallel()
	for _, kv := range []string{
		`features.network_proxy.credentials.n.env=["NAME"]`,
		`profiles.p.features.network_proxy.credentials.n.env=["NAME"]`,
		`features.network_proxy.credentials.n={env=["NAME"]}`,
		"shell_environment_policy.inherit=core",
		"shell_environment_policy.ignore_default_excludes=true",
	} {
		if _, err := ParseManifestBytes(codexManifest("codex", []string{"-c", kv})); err != nil {
			t.Errorf("%s: refused: %v", kv, err)
		}
	}
	for _, kv := range []string{
		"features.network_proxy.credentials.n.env.X=" + secretSentinel,
		`features.network_proxy.credentials.n.env={X="` + secretSentinel + `"}`,
		`features.network_proxy.credentials.n.env=[{X="` + secretSentinel + `"}]`,
		"features.network_proxy.credentials.env=" + secretSentinel,
		"features.network_proxy.credentials.n.sub.env=" + secretSentinel,
		"features.other.credentials.n.env=" + secretSentinel,
		"x.features.network_proxy.credentials.n.env=" + secretSentinel,
		"features.network_proxy.credentials.n.http_headers=" + secretSentinel,
	} {
		if _, err := ParseManifestBytes(codexManifest("codex", []string{"-c", kv})); err == nil {
			t.Errorf("accepted, want a refusal: %s", strings.ReplaceAll(kv, secretSentinel, "<value>"))
		}
	}
}
