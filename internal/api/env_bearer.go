package api

import (
	"fmt"
	"maps"
	"slices"
)

// BearerEnvKeys are the keys of env that carry a literal credential, in order:
// those BackendBearerEnv names, whatever their value. Launch drops such a key by
// name and a backend overlay refuses it, so an empty value does nothing either.
func BearerEnvKeys(env map[string]string) []string {
	var keys []string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if BackendBearerEnv(k) {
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
