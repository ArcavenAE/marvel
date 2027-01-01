package main

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The operator is told the command that replaces the seat, and what a revoke
// does to a role that is health checked by its heartbeat.
func TestRevokeNoticeNamesTheShiftCommandAndTheHealthcheck(t *testing.T) {
	got := revokeNotice(daemonrpc.SessionRevokeResult{SessionKey: "ws/squad-worker-g1-0", Team: "ws/squad"})
	for _, want := range []string{
		"marvel shift ws/squad --session ws/squad-worker-g1-0 --no-handoff",
		"heartbeat healthcheck",
		"restart policy",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("notice = %q, want it to contain %q", got, want)
		}
	}
}
