package firstrun

import (
	"strings"
	"testing"
)

// The development-channels consent prompt a restarted seat stops at is a
// screen marvel answers with one key: option 1, "I am using this for local
// development". Without a row for it every restarted seat waits for a person.
func TestTableCarriesTheDevChannelsConsentRowAnsweredWithOptionOne(t *testing.T) {
	var found *Row
	for i, r := range Rows() {
		if r.ID == "dev-channels-consent" {
			found = &Rows()[i]
		}
	}
	if found == nil {
		t.Fatal("no dev-channels-consent row in the first-run table")
	}
	if found.Action != ActionKey {
		t.Errorf("action = %q, want %q", found.Action, ActionKey)
	}
	if !strings.Contains(found.Answer, "option 1") {
		t.Errorf("answer = %q, want it to name option 1", found.Answer)
	}
}
