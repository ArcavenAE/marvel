package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A transcript script starts a scratch daemon in the background and then waits
// until it answers. The wait has to use a verb the daemon refuses while it is
// still adopting tmux state, because `get` is one of the reads the daemon
// answers during adoption (Starting is true for it in internal/daemon/methods.go).
// A wait on `get sessions` ends before the daemon accepts `work` or `run`, and the
// first of those fails with "daemon is starting: adopting tmux state, retry"
// (Tapes run 46328936295, E1). `reap` with no --confirm only lists, and the
// daemon holds it until adoption ends, so it is the read the wait uses.
//
// The C3, E1 and M3 scripts each run the same shape: `daemon_pid=$!`, an `until`
// loop, then the first verb that changes state.

var (
	daemonReadyMutating = regexp.MustCompile(`(?:\bm|\bmarvel|\bbeat) +(?:marvel +)?(?:work|run)\b`)
	daemonReadyHeld     = regexp.MustCompile(`\bbounded +[0-9]+ +mb? reap\b`)
	daemonReadyNegated  = regexp.MustCompile(`^\s*until\s+!`)
)

// daemonReadyProblems reads one script's code lines and returns what is wrong
// with the wait between the daemon start and the first state-changing verb.
func daemonReadyProblems(lines []string) []string {
	start := -1
	for i, l := range lines {
		if strings.Contains(l, "daemon_pid=$!") {
			start = i
			break
		}
	}
	if start < 0 {
		return []string{"no `daemon_pid=$!` line, so the reader cannot find where the daemon starts"}
	}
	first := -1
	for i := start + 1; i < len(lines); i++ {
		if daemonReadyMutating.MatchString(lines[i]) {
			first = i
			break
		}
	}
	if first < 0 {
		return []string{"no `work` or `run` verb after the daemon starts, so the reader has nothing to order the wait against"}
	}
	loop := -1
	for i := start + 1; i < first; i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "until ") {
			loop = i
			break
		}
	}
	if loop < 0 {
		return []string{"no `until` wait between the daemon start and the first `work` or `run`"}
	}
	var out []string
	cond := lines[loop]
	if strings.Contains(cond, "get sessions") {
		out = append(out, "the wait is `"+strings.TrimSpace(cond)+"`; `get` is answered while the daemon is adopting, so the wait ends too early")
	}
	if !daemonReadyHeld.MatchString(cond) {
		out = append(out, "the wait is `"+strings.TrimSpace(cond)+"`, which is not `bounded <n> m reap` (or `mb`, the helper C3 gives bounded): the verb the daemon holds while adopting, with a bound on the call itself")
	}
	for _, flag := range []string{"--confirm", "--homes", "--empty-bases"} {
		if strings.Contains(cond, flag) {
			out = append(out, "the wait passes "+flag+", so it is not the list-only form of reap")
		}
	}
	if strings.Contains(cond, "|") {
		out = append(out, "the wait has a pipe, so the loop reads the last command's status and not reap's")
	}
	if daemonReadyNegated.MatchString(cond) {
		out = append(out, "the wait is negated (`until !`), so it ends on the first refusal")
	}
	body := strings.Join(lines[loop:min(loop+6, first)], "\n")
	if !strings.Contains(body, "SECONDS") || !strings.Contains(body, "die") {
		out = append(out, "the wait has no bound that dies; it must check SECONDS and call die")
	}
	return out
}

func daemonReadyCode(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", name+"-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/%s-transcript.sh cannot be read: %v", name, err)
	}
	var out []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// The reader finds what it claims: a get-sessions wait, a missing bound and a
// missing wait are refused, and the reap wait with a bound passes.
func TestDaemonReadyReaderReadsWhatItClaims(t *testing.T) {
	good := []string{
		"daemon_pid=$!",
		"end=$((SECONDS + 30))",
		"until bounded 5 m reap >/dev/null 2>&1; do",
		"  daemon_alive || die \"gone\"",
		"  ((SECONDS < end)) || die \"slow\"",
		"  sleep 0.3",
		"done",
		"bounded 30 m work tour.toml",
	}
	for _, c := range []struct {
		name  string
		lines []string
		bad   bool
	}{
		{"reap wait", good, false},
		{"reap wait under mb, the helper without a subshell", []string{good[0], good[1], "until bounded 5 mb reap >/dev/null 2>&1; do", good[3], good[4], good[5], good[6], good[7]}, false},
		{"get sessions wait", []string{good[0], good[1], "until bounded 5 m get sessions >/dev/null 2>&1; do", good[3], good[4], good[5], good[6], good[7]}, true},
		{"no bound", []string{good[0], good[2], good[5], good[6], good[7]}, true},
		{"no wait", []string{good[0], good[7]}, true},
		{"run first", []string{good[0], good[1], good[2], good[3], good[4], good[6], "beat run marvel-simulator"}, false},
		{"no daemon start", []string{good[7]}, true},
		{"reap with --confirm", []string{good[0], good[1], "until bounded 5 m reap --confirm >/dev/null 2>&1; do", good[3], good[4], good[5], good[6], good[7]}, true},
		{"reap with --homes", []string{good[0], good[1], "until bounded 5 m reap --homes >/dev/null 2>&1; do", good[3], good[4], good[5], good[6], good[7]}, true},
		{"reap with --empty-bases", []string{good[0], good[1], "until bounded 5 m reap --empty-bases >/dev/null 2>&1; do", good[3], good[4], good[5], good[6], good[7]}, true},
		{"reap in a pipe", []string{good[0], good[1], "until bounded 5 m reap 2>&1 | grep -v starting; do", good[3], good[4], good[5], good[6], good[7]}, true},
		{"reap with no bound on the call", []string{good[0], good[1], "until m reap >/dev/null 2>&1; do", good[3], good[4], good[5], good[6], good[7]}, true},
		{"negated reap", []string{good[0], good[1], "until ! bounded 5 m reap >/dev/null 2>&1; do", good[3], good[4], good[5], good[6], good[7]}, true},
	} {
		if got := len(daemonReadyProblems(c.lines)) > 0; got != c.bad {
			t.Errorf("%s: reports a problem = %v, want %v: %v", c.name, got, c.bad, daemonReadyProblems(c.lines))
		}
	}
}

func TestTranscriptScriptsWaitForTheDaemonToFinishAdopting(t *testing.T) {
	// c1 is not here: its recording runs a scratch bus and the director-mcp shim and
	// starts no marvel daemon, so there is no adoption to wait for.
	for _, name := range []string{"c3", "e1", "e2", "m3"} {
		for _, p := range daemonReadyProblems(daemonReadyCode(t, name)) {
			t.Errorf("scripts/%s-transcript.sh: %s", name, p)
		}
	}
}
