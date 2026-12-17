package api

import (
	"fmt"
	"maps"
	"slices"
)

// BearerEnvKeys are the keys of env that would rest a literal credential, in
// order: those BackendBearerEnv names, with a value. An exactly empty value
// pins a competing key off and puts nothing at rest, so it is not one.
func BearerEnvKeys(env map[string]string) []string {
	var keys []string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if env[k] != "" && BackendBearerEnv(k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// BearerEnvRefusal refuses an env that holds a literal credential, which marvel
// would write to its state file (ADR-009). It judges key names, and its error
// carries the first such key and never a value.
func BearerEnvRefusal(env map[string]string) error {
	keys := BearerEnvKeys(env)
	if len(keys) == 0 {
		return nil
	}
	return fmt.Errorf("env key %q carries a literal credential and is refused; declare a helper pointer (apiKeyHelper or awsCredentialExport) instead", keys[0])
}
