package runtime

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
)

// At launch a declared env key that is not a variable name is left out, and the
// keys beside it are kept.
func TestMergeDeclaredEnvLeavesOutMalformedKeys(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	for _, key := range []string{"", "1A", " A", "A tail", "A-tail", "A.tail", "A:tail", "A=tail"} {
		env := map[string]string{}
		MergeDeclaredEnv(env, "s", "role env", map[string]string{key: "v", "EDITOR": "vi"})
		if _, ok := env[key]; ok {
			t.Errorf("%q reached the env", key)
		}
		if env["EDITOR"] != "vi" {
			t.Errorf("beside %q, EDITOR = %q, want vi", key, env["EDITOR"])
		}
	}
	if !strings.Contains(logs.String(), "variable name") {
		t.Errorf("nothing says why a key was left out:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "tail") {
		t.Errorf("the log quotes past the leading name characters:\n%s", logs.String())
	}
}
