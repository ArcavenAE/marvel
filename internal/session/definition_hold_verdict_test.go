package session

import (
	"errors"
	"testing"
	"time"
)

// A start that fails late answers only the check it came from.
func TestALateFailureKeepsANewerPass(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	sess := builderSession()
	old := time.Now().UTC().Add(-time.Minute)
	newer := &passedCheck{inputs: "same", at: time.Now().UTC()}
	check := &libraryCheck{inputs: "same", at: newer.at, passed: newer}
	mgr.libraryMu.Lock()
	if mgr.libraryChecks == nil {
		mgr.libraryChecks = map[string]*libraryCheck{}
	}
	mgr.libraryChecks["acme/squad/builder"] = check
	mgr.libraryMu.Unlock()

	mgr.holdVerdict(sess, &passedCheck{inputs: "same", at: old}, errors.New("tmux refused the pane"))
	if check.passed != newer || check.verdict != "" {
		t.Errorf("passed = %v, verdict = %q, want the newer pass untouched", check.passed, check.verdict)
	}
}
