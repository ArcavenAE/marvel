package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The advice after a revoke and the replacement agree on a running seat that is
// ending.
func TestTheReplaceAdviceAgreesWithReplaceSession(t *testing.T) {
	f := newReplFixture(t, "test-repl-advice", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	if err := f.store.UpdateSession(a.Key(), func(s *api.Session) error { s.Ending = true; return nil }); err != nil {
		t.Fatal(err)
	}
	sess, err := f.store.GetSession(a.Key())
	if err != nil {
		t.Fatal(err)
	}

	advice := f.ctrl.ReplaceRefusal(sess)
	replaced := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true})

	if advice != "" || replaced != nil {
		t.Errorf("advice %q and ReplaceSession error %v, want both to allow it", advice, replaced)
	}
}
