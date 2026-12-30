package team

import (
	"runtime"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// fataler is the part of *testing.T that mustRoleHealth uses, so a test can
// watch it fail without failing itself.
type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

// recordingT records Fatalf and stops the calling goroutine the way
// *testing.T does, so code after the call does not run.
type recordingT struct {
	msg   string
	fatal bool
}

func (r *recordingT) Helper() {}

func (r *recordingT) Fatalf(format string, args ...any) {
	r.fatal = true
	r.msg = format
	runtime.Goexit()
}

// mustRoleHealth returns the snapshot for a role and fails the test when none
// was recorded. A bare `rh, _ := ctrl.RoleHealthSnapshot(...)` hands a nil to
// the next line when setup failed, and one failed setup then panics the whole
// test binary and skips every test after it.
func mustRoleHealth(t fataler, ctrl *Controller, workspace, team, role string) *RoleHealth {
	t.Helper()
	rh, ok := ctrl.RoleHealthSnapshot(workspace, team, role)
	if !ok {
		t.Fatalf("no health recorded for %s/%s/%s (the session may not have been created)", workspace, team, role)
	}
	return rh
}

func TestMustRoleHealthFailsTheTestWhenNothingWasRecorded(t *testing.T) {
	ctrl := NewController(api.NewStore(), nil)
	rec := &recordingT{}
	var rh *RoleHealth
	finished := make(chan struct{})
	go func() {
		// Goexit, which recordingT.Fatalf calls, runs deferred calls, so the
		// channel closes whether or not the helper returned.
		defer close(finished)
		rh = mustRoleHealth(rec, ctrl, "ws", "squad", "worker")
	}()
	<-finished
	if !rec.fatal {
		t.Fatalf("mustRoleHealth returned %v without failing the test", rh)
	}
	if !strings.Contains(rec.msg, "no health") {
		t.Errorf("failure message %q does not say no health was recorded", rec.msg)
	}
}
