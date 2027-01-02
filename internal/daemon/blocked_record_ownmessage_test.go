package daemon

import (
	"testing"
	"time"
)

// recCallOf is a call entry of one message.
func recCallOf(at, msg, id, tool string) string {
	return jsonLine(map[string]any{"type": "assistant", "timestamp": at, "message": map[string]any{
		"id": msg, "content": []map[string]any{{"type": "tool_use", "id": id, "name": tool}},
	}})
}

// Claude Code can write a message's second call after the first call's result.
func TestACallOfTheRefusedCallsOwnMessageIsNotALaterCall(t *testing.T) {
	r := followRig(t)
	r.add(
		recCallOf(r.ago(9*time.Minute), "m1", "c1", "Bash"),
		recRefused(r.ago(8*time.Minute), "c1", "Deploy"),
		// Written later than the refusal: only the message says it is not later.
		recCallOf(r.ago(7*time.Minute+30*time.Second), "m1", "c2", "Read"),
		recDone(r.ago(7*time.Minute), "c2"),
	)
	r.pass()
	r.wantCause("c1")
	r.add(recCallOf(r.ago(time.Minute), "m2", "c3", "Read"))
	r.pass()
	r.wantNoCause()
}
