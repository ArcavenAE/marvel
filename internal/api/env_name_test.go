package api

import (
	"fmt"
	"strings"
	"testing"
)

// Declared env keys that are not variable names. A refusal quotes no more of
// one than its leading name characters, so "tail" never shows.
var malformedEnvNames = []string{"", "1A", " A", "A tail", "A-tail", "A.tail", "A:tail", "A=tail"}

func envKeyManifest(section, key string) []byte {
	m := "[workspace]\nname = \"ws\"\n[[team]]\nname = \"crew\"\n[[team.role]]\nname = \"worker\"\nreplicas = 1\n[team.role.runtime]\nimage = \"claude\"\ncommand = \"claude\"\n"
	if section == "account.env" {
		m += "[[account]]\nname = \"spare\"\nharness = \"claude\"\n"
	}
	return []byte(m + fmt.Sprintf("[%s]\n%q = \"v\"\n", section, key))
}

func TestApplyValidatesDeclaredEnvKeys(t *testing.T) {
	t.Parallel()
	for _, section := range []string{"team.role.runtime.env", "account.env"} {
		for _, key := range malformedEnvNames {
			_, err := ParseManifestBytes(envKeyManifest(section, key))
			if err == nil || !strings.Contains(err.Error(), "variable name") {
				t.Errorf("%s %q: err = %v, want a refusal that says it is not a variable name", section, key, err)
				continue
			}
			if strings.Contains(err.Error(), "tail") {
				t.Errorf("%s %q: the error quotes past the leading name characters: %v", section, key, err)
			}
		}
		for _, key := range []string{"EDITOR", "_x", "a1_B"} {
			if _, err := ParseManifestBytes(envKeyManifest(section, key)); err != nil {
				t.Errorf("%s %q is refused: %v", section, key, err)
			}
		}
	}
}

func TestBackendOverlayValidatesEnvKeys(t *testing.T) {
	t.Parallel()
	for _, key := range malformedEnvNames {
		_, err := BuildBackendOverlay(BackendOverlay{Mode: BackendBedrock, Extra: map[string]string{key: "v"}})
		if err == nil || !strings.Contains(err.Error(), "variable name") || strings.Contains(err.Error(), "tail") {
			t.Errorf("%q: err = %v, want a refusal that says it is not a variable name", key, err)
		}
	}
}
