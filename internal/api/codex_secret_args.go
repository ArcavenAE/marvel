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
// one of these, so env_key, env_vars and env_http_headers stay allowed.
var codexSecretSegments = map[string]bool{
	"experimental_bearer_token": true,
	"bearer_token":              true,
	"env":                       true,
	"http_headers":              true,
	"query_params":              true,
}

// CodexSecretArgRefusal refuses a codex runtime whose -c or --config overrides
// would put a literal secret in runtime.args, which marvel writes to its state
// file and its log (ADR-009). It judges key names only, as BackendBearerEnv
// does, and its error carries the key path and never a value.
func CodexSecretArgRefusal(rt Runtime) error {
	key := codexSecretArgKey(rt)
	if key == "" {
		return nil
	}
	return fmt.Errorf("codex config key %q may carry a literal secret and is refused in args; use auth.command, env_key, bearer_token_env_var or env_http_headers", key)
}

// codexSecretArgKey returns the path of the first refused config key in the
// args, including args written inside the command word, or "".
func codexSecretArgKey(rt Runtime) string {
	words := strings.Fields(rt.Command)
	codex := rt.Name == "codex"
	if len(words) > 0 {
		codex = codex || filepath.Base(words[0]) == "codex"
		words = words[1:]
	}
	if !codex {
		return ""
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
		var path []string
		for _, seg := range strings.Split(key, ".") {
			path = append(path, strings.Trim(strings.TrimSpace(seg), `"'`))
			if codexSecretSegments[path[len(path)-1]] {
				return strings.Join(path, ".")
			}
		}
		// An inline table or array carries keys of its own. A value that is not
		// TOML is a plain string to codex; the decode error is dropped because
		// it can quote the value.
		var doc map[string]any
		if _, err := toml.Decode("v = "+value, &doc); err != nil {
			continue
		}
		if found := codexSecretKeyIn(doc["v"], path); found != "" {
			return found
		}
	}
	return ""
}

// codexSecretKeyIn walks the key names of a decoded value under path.
func codexSecretKeyIn(v any, path []string) string {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			sub := append(slices.Clone(path), k)
			if codexSecretSegments[k] {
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
