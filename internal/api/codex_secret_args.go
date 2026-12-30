package api

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// codexSecretSegments are the codex config key names under which a value can be
// a literal credential. A key is refused when any segment of its path is exactly
// one of these, so env_key, env_vars and env_http_headers stay allowed. The one
// exception is in codexEnvNameList. Segments are matched without regard to case,
// so the names here are lower case.
var codexSecretSegments = map[string]bool{
	"experimental_bearer_token": true,
	"bearer_token":              true,
	"env":                       true,
	"http_headers":              true,
	// OTLP exporter headers, under otel.exporter, otel.metrics_exporter and
	// otel.trace_exporter (openai/codex 03c1097d schema).
	"headers":      true,
	"query_params": true,
}

// codexSecretKey reports whether the config key at path, holding value, is
// refused.
func codexSecretKey(path []string, value any) bool {
	lower := make([]string, len(path))
	for i, seg := range path {
		lower[i] = strings.ToLower(seg)
	}
	path = lower
	// shell_environment_policy.set puts literal values into the seat's
	// environment, with or without a profile.
	if p := codexUnprofiled(path); len(p) == 2 && p[0] == "shell_environment_policy" && p[1] == "set" {
		return true
	}
	return codexSecretSegments[path[len(path)-1]] && !codexEnvNameList(path, value)
}

// codexEnvNameList reports whether path is a network proxy credential's env,
// which is a list of variable names and not values (openai/codex 03c1097d,
// codex-rs/core/config.schema.json, CredentialProviderConfig). Exactly that
// path, with or without a profile, and only while it holds an array of strings:
// anything else there is a value like any other. path is lower case.
func codexEnvNameList(path []string, value any) bool {
	p := codexUnprofiled(path)
	if len(p) != 5 || p[0] != "features" || p[1] != "network_proxy" || p[2] != "credentials" || p[4] != "env" {
		return false
	}
	list, ok := value.([]any)
	return ok && !slices.ContainsFunc(list, func(e any) bool { _, name := e.(string); return !name })
}

// codexUnprofiled is path without a leading profiles.<name>.
func codexUnprofiled(path []string) []string {
	if len(path) > 2 && path[0] == "profiles" {
		return path[2:]
	}
	return path
}

// CodexSecretArgRefusal refuses a codex runtime whose -c or --config overrides
// would put a literal secret in runtime.args, which marvel writes to its state
// file and its log (ADR-009). It judges key names only, as BackendBearerEnv
// does, and its error carries the key path and never a value.
//
// Every segment is judged, names the operator chose included, so a server or
// table named env or headers is refused too. The error says so, because the
// remedy is to rename it. Matching by position in the codex schema would allow
// those names, and is not done here.
func CodexSecretArgRefusal(rt Runtime) error {
	key, undecodable := codexSecretArgKey(rt)
	if key == "" {
		return nil
	}
	if undecodable {
		return fmt.Errorf("codex config key %q holds a table or array that does not decode, so its key names cannot be checked; it is refused in args", key)
	}
	// A key refused by name ends in the segment that matched.
	why := ""
	if seg := key[strings.LastIndex(key, ".")+1:]; codexSecretSegments[strings.ToLower(seg)] {
		why = fmt.Sprintf(" (segment %q; rename a server or table you gave that name)", seg)
	}
	return fmt.Errorf("codex config key %q may carry a literal secret and is refused in args%s; use auth.command, env_key, bearer_token_env_var or env_http_headers", key, why)
}

// codexSecretArgKey returns the path of the first refused config key in the
// args, including args written inside the command word, or "". undecodable
// reports that it was refused because its value could not be read.
func codexSecretArgKey(rt Runtime) (key string, undecodable bool) {
	words := strings.Fields(rt.Command)
	codex := rt.Name == "codex"
	if len(words) > 0 {
		codex = codex || filepath.Base(words[0]) == "codex"
		words = words[1:]
	}
	if !codex {
		return "", false
	}
	args := append(words, rt.Args...)
	for i, a := range args {
		override := ""
		switch {
		case a == "-c" || a == "--config":
			if i+1 < len(args) {
				override = args[i+1]
			}
		case strings.HasPrefix(a, "--config="):
			override = strings.TrimPrefix(a, "--config=")
		case strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--"):
			override = strings.TrimPrefix(a[2:], "=")
		}
		if override == "" {
			continue
		}
		key, value, _ := strings.Cut(override, "=")
		// A value that is not TOML is a plain string to codex and leaves doc
		// empty. The decode error is dropped because it can quote the value.
		var doc map[string]any
		_, decodeErr := toml.Decode("v = "+value, &doc)
		if decodeErr != nil {
			doc = nil
		}
		var segs, path []string
		for _, seg := range strings.Split(key, ".") {
			segs = append(segs, strings.Trim(strings.TrimSpace(seg), `"'`))
		}
		for n := range segs {
			path = segs[:n+1]
			// Only the last segment holds the decoded value; an earlier one
			// holds a table by construction.
			var held any = map[string]any{}
			if n == len(segs)-1 {
				held = doc["v"]
			}
			if codexSecretKey(path, held) {
				return strings.Join(path, "."), false
			}
		}
		// A table or array the decoder rejects cannot be walked for its key
		// names, so it is refused.
		if v := strings.TrimSpace(value); decodeErr != nil && (strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[")) {
			return strings.Join(segs, "."), true
		}
		// An inline table or array carries keys of its own.
		if found := codexSecretKeyIn(doc["v"], path); found != "" {
			return found, false
		}
	}
	return "", false
}

// codexSecretKeyIn walks the key names of a decoded value under path.
func codexSecretKeyIn(v any, path []string) string {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			sub := append(slices.Clone(path), k)
			if codexSecretKey(sub, t[k]) {
				return strings.Join(sub, ".")
			}
			if found := codexSecretKeyIn(t[k], sub); found != "" {
				return found
			}
		}
	case []any:
		for _, e := range t {
			if found := codexSecretKeyIn(e, path); found != "" {
				return found
			}
		}
	case []map[string]any:
		for _, e := range t {
			if found := codexSecretKeyIn(e, path); found != "" {
				return found
			}
		}
	}
	return ""
}
