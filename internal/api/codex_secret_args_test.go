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

// refusedIn asserts that each value of shapes is refused in every argument form,
// naming key and never carrying the sentinel.
func refusedIn(t *testing.T, forms []string, shapes []struct{ kv, key string }) {
	t.Helper()
	for _, form := range forms {
		for _, s := range shapes {
			shown := strings.ReplaceAll(s.kv, secretSentinel, "<value>")
			_, err := ParseManifestBytes(codexManifest("codex", codexArgForms[form](s.kv)))
			if err == nil {
				t.Errorf("%s %s: accepted, want a refusal", form, shown)
				continue
			}
			if !strings.Contains(err.Error(), s.key) {
				t.Errorf("%s %s: error does not name %s: %v", form, shown, s.key, err)
			}
			if strings.Contains(err.Error(), secretSentinel) {
				t.Errorf("%s %s: error carries the value", form, shown)
			}
		}
	}
}

// The exempted path holds a list of variable names, so anything else there is
// refused: it would be stored and logged like any other value.
func TestApplyRefusesAnythingButAStringListAtTheCredentialEnv(t *testing.T) {
	t.Parallel()
	var shapes []struct{ kv, key string }
	for _, key := range []string{"features.network_proxy.credentials.n.env", "profiles.p.features.network_proxy.credentials.n.env"} {
		for _, v := range []string{`"` + secretSentinel + `"`, secretSentinel, "12345", `["NAME",1]`, `["NAME",{X="` + secretSentinel + `"}]`} {
			shapes = append(shapes, struct{ kv, key string }{key + "=" + v, key})
		}
	}
	refusedIn(t, []string{"-c k=v", "--config=k=v"}, shapes)
}

// OTLP exporter headers carry authorization values (openai/codex 03c1097d
// schema), so a headers segment is refused at any depth.
func TestApplyRefusesExporterHeaders(t *testing.T) {
	t.Parallel()
	var shapes []struct{ kv, key string }
	for _, exporter := range []string{"otel.exporter", "otel.metrics_exporter", "otel.trace_exporter"} {
		for _, proto := range []string{"otlp-http", "otlp-grpc"} {
			key := exporter + "." + proto + ".headers"
			shapes = append(shapes,
				struct{ kv, key string }{key + ".Authorization=" + secretSentinel, key},
				struct{ kv, key string }{exporter + "={" + proto + `={headers={Authorization="` + secretSentinel + `"}}}`, key},
			)
		}
	}
	refusedIn(t, []string{"-c k=v", "--config k=v"}, shapes)
	if _, err := ParseManifestBytes(codexManifest("codex", []string{"-c", `model_providers.x.env_http_headers={Authorization="VAR"}`})); err != nil {
		t.Errorf("env_http_headers was refused: %v", err)
	}
}

// A table or array the decoder rejects cannot be walked for key names, so it is
// refused rather than let through.
func TestApplyRefusesAMalformedTableValue(t *testing.T) {
	t.Parallel()
	refusedIn(t, []string{"-c k=v", "--config=k=v"}, []struct{ kv, key string }{
		{`mcp_servers.x={env={K="` + secretSentinel + `"}`, "mcp_servers.x"},
		{`mcp_servers.x={K=` + secretSentinel + `}`, "mcp_servers.x"},
		{`mcp_servers.x=[{K="` + secretSentinel + `"}`, "mcp_servers.x"},
		{`mcp_servers.x=  {env=` + secretSentinel, "mcp_servers.x"},
	})
}

// Key names are matched without regard to case.
func TestApplyRefusesSecretKeysInAnyCase(t *testing.T) {
	t.Parallel()
	refusedIn(t, []string{"-c k=v"}, []struct{ kv, key string }{
		{"MCP_SERVERS.x.ENV.K=" + secretSentinel, "MCP_SERVERS.x.ENV"},
		{"model_providers.x.Experimental_Bearer_Token=" + secretSentinel, "model_providers.x.Experimental_Bearer_Token"},
		{`mcp_servers.x={Env={K="` + secretSentinel + `"}}`, "mcp_servers.x.Env"},
		{"Profiles.p.Shell_Environment_Policy.SET.K=" + secretSentinel, "Profiles.p.Shell_Environment_Policy.SET"},
		{`Features.Network_Proxy.Credentials.n.ENV="` + secretSentinel + `"`, "Features.Network_Proxy.Credentials.n.ENV"},
	})
	if _, err := ParseManifestBytes(codexManifest("codex", []string{"-c", `Features.Network_Proxy.Credentials.n.ENV=["NAME"]`})); err != nil {
		t.Errorf("the exempted path was refused in another case: %v", err)
	}
}

// A name the operator chose can match a refused segment. The refusal stands, and
// the error says which segment matched and that such a name must be renamed.
func TestApplyRefusalNamesTheSegmentAndTheRename(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ kv, key, segment string }{
		{`mcp_servers.headers.command="` + secretSentinel + `"`, "mcp_servers.headers", "headers"},
		{`mcp_servers.ENV.command="` + secretSentinel + `"`, "mcp_servers.ENV", "ENV"},
		{`mcp_servers={headers={command="` + secretSentinel + `"}}`, "mcp_servers.headers", "headers"},
	} {
		shown := strings.ReplaceAll(c.kv, secretSentinel, "<value>")
		_, err := ParseManifestBytes(codexManifest("codex", []string{"-c", c.kv}))
		if err == nil {
			t.Errorf("%s: accepted, want a refusal", shown)
			continue
		}
		for _, want := range []string{`"` + c.key + `"`, `segment "` + c.segment + `"`, "rename"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error lacks %s: %v", shown, want, err)
			}
		}
		if strings.Contains(err.Error(), secretSentinel) {
			t.Errorf("%s: error carries the value", shown)
		}
	}
}

// Rename advice is only for a segment that matched by name. The shell
// environment rule and an undecodable value are refused for other reasons.
func TestApplyRefusalGivesNoRenameAdviceWithoutANameMatch(t *testing.T) {
	t.Parallel()
	for kv, want := range map[string]string{
		"shell_environment_policy.set.K=" + secretSentinel: `"shell_environment_policy.set"`,
		`mcp_servers.x={K=` + secretSentinel + `}`:         "does not decode",
	} {
		shown := strings.ReplaceAll(kv, secretSentinel, "<value>")
		_, err := ParseManifestBytes(codexManifest("codex", []string{"-c", kv}))
		if err == nil {
			t.Errorf("%s: accepted, want a refusal", shown)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error lacks %s: %v", shown, want, err)
		}
		if strings.Contains(err.Error(), "rename") || strings.Contains(err.Error(), secretSentinel) {
			t.Errorf("%s: error carries rename advice or the value", shown)
		}
	}
}
