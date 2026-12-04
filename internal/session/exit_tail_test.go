package session

import (
	"strings"
	"testing"
)

func TestScrubCredentialsLeavesPlainTextAndNames(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"cast-launch: slice.sh refused the cast; not starting the harness",
		"sandbox profile /Users/x/.marvel/run/sandbox/aae-arcaven-kinu-architect-g52-0-dnbjzzxdyfo0.sb",
		"cast-launch: arcaven-kinu-architect-g52-0 -> role/architect as agent://arcaven-kinu/arcaven-kinu-architect-g52-0",
	} {
		if got := scrubCredentials(line); got != line {
			t.Errorf("scrubCredentials(%q) = %q, want it unchanged", line, got)
		}
	}
}

func TestScrubCredentialsReplacesWhatReadsAsACredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, line, gone string }{
		{"key prefix", "using sk-ant-api03-AbCdEfGhIjKlMnOp now", "AbCdEfGhIjKlMnOp"},
		{"bearer", "Authorization: Bearer abc123def456ghi789", "abc123def456ghi789"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.cGF5bG9hZA.c2ln here", "cGF5bG9hZA"},
		{"named assignment", "DIRECTOR_NATS_PASS=hunter2hunter2", "hunter2hunter2"},
		{"named colon", "client_secret: s3cr3t-value", "s3cr3t-value"},
		{"opaque run", "blob Zm9vQmFyMTIzNDU2Nzg5MEFiQ2RFZkdoSWpLbE1uT3BRcg end", "Zm9vQmFyMTIzNDU2Nzg5MEFiQ2RFZkdoSWpLbE1uT3BRcg"},
	} {
		got := scrubCredentials(tc.line)
		if strings.Contains(got, tc.gone) || !strings.Contains(got, redacted) {
			t.Errorf("%s: scrubCredentials(%q) = %q, want %q replaced", tc.name, tc.line, got, tc.gone)
		}
	}
}

func TestExitTailKeepsTheLastLinesAndDropsTmuxsDeadNotice(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := 0; i < 30; i++ {
		b.WriteString("line ")
		b.WriteString(strings.Repeat("x", i))
		b.WriteString("\n")
	}
	b.WriteString("the reason\n\nPane is dead (status 3, Fri Dec  4 01:49:13 2026)\n\n")
	got := exitTail(b.String())
	if !strings.HasSuffix(got, "the reason") {
		t.Errorf("exitTail = %q, want it to end with the last real line", got)
	}
	if strings.Contains(got, "Pane is dead") {
		t.Errorf("exitTail = %q, want tmux's own dead notice dropped", got)
	}
	if n := strings.Count(got, " | ") + 1; n != exitTailLines {
		t.Errorf("exitTail kept %d lines, want %d", n, exitTailLines)
	}
	if exitTail("\n\nPane is dead (status 1, now)\n") != "" {
		t.Error("a capture with only tmux's notice must give an empty tail")
	}
}
