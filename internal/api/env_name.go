package api

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
)

var (
	envNameRE     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	envNameLeadRE = regexp.MustCompile(`^[A-Za-z0-9_]*`)
)

// IsEnvName reports whether k is a variable name: letters, digits and _, not
// starting with a digit. It is the one rule for every declared env key.
func IsEnvName(k string) bool { return envNameRE.MatchString(k) }

// EnvNameLead is the leading run of name characters in k, which is all a
// message quotes of a key that is not a variable name.
func EnvNameLead(k string) string { return envNameLeadRE.FindString(k) }

// EnvNameRefusal refuses an env with a key that is not a variable name. It
// judges keys only, in order, and never carries a value.
func EnvNameRefusal(env map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if !IsEnvName(k) {
			return fmt.Errorf("env key starting %q is not a variable name (letters, digits and _, not starting with a digit)", EnvNameLead(k))
		}
	}
	return nil
}
