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

// A launcher's dying words most often carry a credential in one of three
// shapes: the userinfo of a URL it failed to dial, a quoted name in a JSON dump
// of its config or an OAuth reply, and its own argv with a flag that takes the
// secret. The name or the host stays so the line still says what failed.
func TestScrubCredentialsReplacesUserinfoQuotedNamesAndFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, line, gone, keep string }{
		{"url userinfo", "dial nats://seat:Hunter2pass@nats.example:4222 refused", "Hunter2pass", "nats.example:4222"},
		{"url userinfo with a path", "connect postgres://app:s3cr3tpw@db/x failed", "s3cr3tpw", "@db/x"},
		{"json quoted password", `{"password": "hunter2hunter2"}`, "hunter2hunter2", `"password"`},
		{"json quoted token with no space", `{"access_token":"ya29.a0AfB_byCabc123def456"}`, "ya29.a0AfB_byCabc123def456", `"access_token"`},
		{"flag password and a space", "run --password hunter2 --verbose", "hunter2", "--verbose"},
		{"flag token and a space", "run --token abcdef123456 --verbose", "abcdef123456", "--verbose"},
		{"flag token and an equals sign", "start --token=abcdef123456 now", "abcdef123456", "now"},
		{"flag api key", "start --api-key k3y-v4lue-here now", "k3y-v4lue-here", "now"},
	} {
		got := scrubCredentials(tc.line)
		if strings.Contains(got, tc.gone) {
			t.Errorf("%s: scrubCredentials(%q) = %q, want %q replaced", tc.name, tc.line, got, tc.gone)
		}
		if !strings.Contains(got, tc.keep) {
			t.Errorf("%s: scrubCredentials(%q) = %q, want %q kept so the line still says what failed", tc.name, tc.line, got, tc.keep)
		}
	}
}

// A URL password may hold "/" and "@", and a URL may have no user. The scrub
// takes the password to the last "@" before whitespace and keeps the scheme,
// the user and the host.
func TestScrubCredentialsTakesTheWholeURLPassword(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, line, gone, keepA, keepB string }{
		{"a slash and a plus in the password", "dial postgres://app:Ab/cD+ef0123==@db failed", "Ab/cD+ef0123==", "postgres://app:", "@db"},
		{"an at sign in the password", "dial nats://seat:p@ss@nats failed", "@ss", "nats://seat:", "@nats"},
		{"no user", "dial redis://:onlypass@cache failed", "onlypass", "redis://:", "@cache"},
	} {
		got := scrubCredentials(tc.line)
		if strings.Contains(got, tc.gone) {
			t.Errorf("%s: scrubCredentials(%q) = %q, want %q replaced", tc.name, tc.line, got, tc.gone)
		}
		if !strings.Contains(got, tc.keepA+redacted+tc.keepB) {
			t.Errorf("%s: scrubCredentials(%q) = %q, want %q kept around the replaced password", tc.name, tc.line, got, tc.keepA+redacted+tc.keepB)
		}
	}
}

// A name that pairs "tokens" with a counter word (used, max, total, count,
// limit, remaining, input, output, prompt, completion) counts something, and its
// value is a number. A plural token name with no counter word still holds
// secrets, and so does a counter name that also holds another secret keyword.
func TestScrubCredentialsLeavesACounterOfTokensAlone(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`{"tokens_used": 1234}`,
		`usage max_tokens=4096 total_tokens: 99`,
		`{"api_tokens_count": 7, "prompt_tokens": 12, "completion_tokens": 30}`,
	} {
		if got := scrubCredentials(line); got != line {
			t.Errorf("scrubCredentials(%q) = %q, want it unchanged", line, got)
		}
	}
	for _, tc := range []struct{ line, gone string }{
		{`{"tokens_used": 1234, "access_token": "ya29.abc123def456"}`, "ya29.abc123def456"},
		{"tokens_secret=hunter2hunter2", "hunter2hunter2"},
		{"tokens_used_secret=hunter2hunter2", "hunter2hunter2"},
		{`{"access_tokens": ["ya29.abc123def456"]}`, "ya29.abc123def456"},
		{"refresh_tokens=rt-abc123def456", "rt-abc123def456"},
		{`{"id_tokens": "idt-abc123def456"}`, "idt-abc123def456"},
	} {
		got := scrubCredentials(tc.line)
		if strings.Contains(got, tc.gone) {
			t.Errorf("scrubCredentials(%q) = %q, want %q replaced", tc.line, got, tc.gone)
		}
	}
}

// The controls for the three shapes above: text that looks near a credential
// and is not one stays as written. A bare 40-hex run is a git sha as often as
// a secret, so it is left to the named-value rules and is not a rule of its own.
func TestScrubCredentialsLeavesNearMissesAlone(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"fetch https://example.com:8443/path?x=1 ok",
		"clone git@github.com:ArcavenAE/marvel.git ok",
		"at commit 0123456789abcdef0123456789abcdef01234567 the build broke",
		"pass --token-file /etc/marvel/token to the launcher",
		"usage: tool --help [--verbose]",
		`{"name": "launcher", "retries": 3}`,
	} {
		if got := scrubCredentials(line); got != line {
			t.Errorf("scrubCredentials(%q) = %q, want it unchanged", line, got)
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

// The caps were pinned after the green, each by a case the other cap cannot
// satisfy: ten lines of about 150 bytes pass the per-line cap and break the
// total, and one long line breaks the per-line cap alone.
func TestExitTailTotalIsCappedAtTheEnd(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := 0; i < exitTailLines; i++ {
		b.WriteString("row ")
		b.WriteString(string(rune('a' + i)))
		b.WriteString(" ")
		b.WriteString(strings.Repeat("x", 146))
		b.WriteString("\n")
	}
	got := exitTail(b.String())
	if len(got) > exitTailBytes {
		t.Errorf("exitTail is %d bytes, want at most %d", len(got), exitTailBytes)
	}
	if !strings.Contains(got, "row j ") {
		t.Errorf("exitTail = %q, want the end of the output kept", got)
	}
}

func TestExitTailCutsALongLine(t *testing.T) {
	t.Parallel()
	got := exitTail("start " + strings.Repeat("y", 300) + "\n")
	if len(got) != exitTailLineBytes {
		t.Errorf("a 306 byte line kept as %d bytes, want %d", len(got), exitTailLineBytes)
	}
	if !strings.HasPrefix(got, "start ") {
		t.Errorf("exitTail = %q, want the line cut at its end", got)
	}
}
