package main

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// A tape starts a scratch daemon in its hidden setup and then waits until it
// answers. The wait has to poll `marvel reap`, with no flag, because the daemon
// answers `get` while it is still adopting tmux state and holds `reap` until
// adoption ends (internal/daemon/starting_reap_test.go). A wait on
// `marvel get sessions` ends early, and the first `work` or `run` after it then
// hits "daemon is starting: adopting tmux state, retry" in the release media, or,
// in E1, a tour with no team. The transcript scripts got the same cure in
// scripts/*-transcript.sh (script_daemon_ready_test.go).
//
// A loop of the form `for i in $(seq 100); do ...reap && break; ...; done` falls
// through to the next line after 100 tries and records the failure as if it had
// worked. The wait has to end the shell when the daemon never answers, as the
// guard on the first setup line does, so the render fails at its first
// Wait+Screen and nothing is published from a daemon that never started.

var (
	tapeReadyDaemonStart = regexp.MustCompile("^Type `marvel daemon [^`]*&` Enter$")
	tapeReadyMutating    = regexp.MustCompile(`\bmarvel +(?:work|run)\b`)
	tapeReadyReap        = regexp.MustCompile(`\bmarvel reap\b`)
	tapeReadyExit        = regexp.MustCompile(`\bexit\b`)
	tapeReadyDone        = regexp.MustCompile(`\bdone\b`)
	// reap is the loop's tested command: `do marvel reap ... && break` or
	// `if marvel reap ...; then`. An echo of the words, or a reap after the loop,
	// does not wait for anything.
	tapeReadyTested = regexp.MustCompile(`(?:\bdo +|\bif +)marvel reap\b[^;]*(?:&& *break|; *then)`)
	// The same, for a reap that runs in the background with a bound beside it:
	// `if marvel reap ... & r=$!; ...; wait $r; s=$?; ...; ((s == 0)); then`. The
	// loop tests the reap's own status, read from the `wait $r` that follows it.
	tapeReadyTestedBound = regexp.MustCompile(`\bif +marvel reap\b[^;]*& *r=\$!;.*\bwait +\$r; *s=\$\?;.*\(\(s == 0\)\); *then`)
)

// tapeReadyProblems reads one tape's commands and returns what is wrong with
// the wait that sits between the daemon start and the first `marvel work` or
// `marvel run`.
func tapeReadyProblems(cmds []hiddenCmd) []string {
	start := -1
	for i, c := range cmds {
		if tapeReadyDaemonStart.MatchString(c.text) {
			start = i
			break
		}
	}
	if start < 0 {
		return []string{"no `Type `marvel daemon ... &` Enter` line, so the reader cannot find where the daemon starts"}
	}
	first := -1
	for i := start + 1; i < len(cmds); i++ {
		if tapeReadyMutating.MatchString(cmds[i].text) {
			first = i
			break
		}
	}
	if first < 0 {
		return []string{"no `marvel work` or `marvel run` after the daemon starts, so the reader has nothing to order the wait against"}
	}
	wait := -1
	for i := start + 1; i <= first; i++ {
		if strings.Contains(cmds[i].text, "seq ") && strings.Contains(cmds[i].text, "sleep") {
			wait = i
			break
		}
	}
	if wait < 0 {
		return []string{"no wait loop between the daemon start and the first `marvel work` or `marvel run`"}
	}
	if wait == first {
		// The first state-changing verb is typed on the wait's own line, so the
		// wait does not come before it.
		return []string{"the first `marvel work` or `marvel run` is on the wait's own line"}
	}
	w := cmds[wait]
	at := func(msg string) string { return "line " + strconv.Itoa(w.line) + ": " + msg }
	var out []string
	if strings.Contains(w.text, "get sessions") {
		out = append(out, at("the wait polls `get sessions`; `get` is answered while the daemon is adopting, so the wait ends too early"))
	}
	if !tapeReadyReap.MatchString(w.text) {
		out = append(out, at("the wait does not poll `marvel reap`, the verb the daemon holds while it adopts"))
	}
	for _, flag := range []string{"--confirm", "--homes", "--empty-bases"} {
		if strings.Contains(w.text, flag) {
			out = append(out, at("the wait passes "+flag+", so it is not the list-only form of reap"))
		}
	}
	loop, after := w.text, ""
	if loc := tapeReadyDone.FindStringIndex(w.text); loc != nil {
		loop, after = w.text[:loc[0]], w.text[loc[1]:]
	}
	if !tapeReadyTested.MatchString(loop) && !tapeReadyTestedBound.MatchString(loop) {
		out = append(out, at("`marvel reap` is not the command the loop tests (`do marvel reap ... && break` or `if marvel reap ...; then`), so the loop does not wait on it"))
	}
	if tapeReadyExit.MatchString(loop) {
		out = append(out, at("the shell ends inside the loop, on the first refusal while the daemon is still adopting; the exit belongs after `done`"))
	}
	if !tapeReadyExit.MatchString(after) {
		out = append(out, at("the wait does not end the shell when the daemon never answers, so it falls through to the first verb after the last try"))
	}
	return out
}

func TestTapeDaemonReadyReaderReadsWhatItClaims(t *testing.T) {
	daemon := "Type `marvel daemon >/dev/null 2>&1 &` Enter"
	good := "Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo daemon never answered; exit 1; }` Enter"
	mk := func(lines ...string) []hiddenCmd {
		var out []hiddenCmd
		for i, l := range lines {
			out = append(out, hiddenCmd{line: i + 1, text: l})
		}
		return out
	}
	bound := strings.Replace(good, "if marvel reap >/dev/null 2>&1; then", "if marvel reap >/dev/null 2>&1 & r=$!; { sleep 5 && kill -KILL $r; } >/dev/null 2>&1 & k=$!; wait $r; s=$?; kill $k 2>/dev/null; wait $k 2>/dev/null; ((s == 0)); then", 1)
	verb := `Type "marvel work examples/tour.toml" Enter`
	for _, c := range []struct {
		name string
		cmds []hiddenCmd
		bad  bool
	}{
		{"reap wait that ends the shell", mk(daemon, good, verb), false},
		{"reap wait with a bound beside it", mk(daemon, bound, verb), false},
		{"bounded reap whose status is never read", mk(daemon, strings.Replace(bound, "wait $r; s=$?;", "wait $k;", 1), verb), true},
		{"run is the first verb", mk(daemon, good, `Type "marvel run marvel-simulator" Enter`), false},
		{"get sessions wait", mk(daemon, "Type `for i in $(seq 100); do marvel get sessions >/dev/null 2>&1 && break; sleep 0.3; done` Enter", verb), true},
		{"reap wait that falls through", mk(daemon, "Type `for i in $(seq 100); do marvel reap >/dev/null 2>&1 && break; sleep 0.3; done` Enter", verb), true},
		{"get sessions wait that ends the shell", mk(daemon, strings.Replace(good, "marvel reap", "marvel get sessions", 1), verb), true},
		{"reap with --confirm", mk(daemon, strings.Replace(good, "marvel reap", "marvel reap --confirm", 1), verb), true},
		{"reap with --homes", mk(daemon, strings.Replace(good, "marvel reap", "marvel reap --homes", 1), verb), true},
		{"reap with --empty-bases", mk(daemon, strings.Replace(good, "marvel reap", "marvel reap --empty-bases", 1), verb), true},
		{"echo only", mk(daemon, "Type `for i in $(seq 100); do echo marvel reap; sleep 0.3; done; echo exit` Enter", verb), true},
		{"exit inside the loop", mk(daemon, "Type `for i in $(seq 100); do marvel reap >/dev/null 2>&1 && break || exit 1; sleep 0.3; done` Enter", verb), true},
		{"reap after the loop", mk(daemon, "Type `for i in $(seq 100); do marvel status && break; sleep 0.3; done; marvel reap || exit 1` Enter", verb), true},
		{"no wait", mk(daemon, verb), true},
		{"no daemon start", mk(good, verb), true},
		{"no verb", mk(daemon, good), true},
		{"verb on the wait's own line", mk(daemon, strings.Replace(good, "done;", "done; marvel work x.toml;", 1)), true},
	} {
		if got := len(tapeReadyProblems(c.cmds)) > 0; got != c.bad {
			t.Errorf("%s: reports a problem = %v, want %v: %v", c.name, got, c.bad, tapeReadyProblems(c.cmds))
		}
	}
}

func TestTapesWaitForTheDaemonToFinishAdopting(t *testing.T) {
	for _, name := range hiddenTapes {
		if name == "c1" {
			// C1 runs a scratch bus and the director-mcp shim and starts no marvel
			// daemon, so there is no adoption to wait for.
			continue
		}
		t.Run(name, func(t *testing.T) {
			for _, p := range tapeReadyProblems(hiddenCommands(readHiddenTape(t, name))) {
				t.Errorf("%s.tape %s", name, p)
			}
		})
	}
}
