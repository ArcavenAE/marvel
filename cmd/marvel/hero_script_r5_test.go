package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Rounds 5 and 6 of the hero transcript script (review of marvel#1809): tmux's
// client returns 1 both for "no server running" and for any other failure to
// connect, and it leaves a stale socket file behind after a server ends, so
// neither a status of 1 nor the socket file proves the server is gone. Cleanup
// always runs kill-server and then a bounded list-sessions that keeps its
// stderr, and counts the server as gone only on status 1 with exactly "no
// server running on <P>" or "error connecting to <P> (No such file or
// directory)", where <P> is the physical socket path. The script also runs
// work, kill and shift only through shown.

// runCleanupFinal runs the script's cleanup function with stand-ins for its
// tmux calls. The first list-sessions returns listRC. kill-server leaves the
// socket file where it is or moves it aside (killMoves). The list-sessions that
// follows kill-server returns finalRC and prints finalMsg to its stderr, which
// the script must capture and read. A socket file is present at the start when
// present is set; it sits where tmux puts it for the run's TMUX_TMPDIR,
// $scratch/t/tmux-<uid>/<server>, and tmux leaves a stale one after a server
// ends.
func runCleanupFinal(t *testing.T, listRC string, present, killMoves bool, finalRC, finalMsg string) (code int, out, calls string) {
	t.Helper()
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	// The run's scratch directory is reached through a link, so the lexical path
	// the script holds differs from the physical one. tmux resolves TMUX_TMPDIR
	// with realpath() (tmux 3.5a, tmux.c expand_paths), so the message carries
	// the physical path.
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(filepath.Join(real, "t", "tmux-"+strconv.Itoa(os.Getuid())), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(real, "t", "tmux-"+strconv.Itoa(os.Getuid()), "hero-x")
	if resolved, err := filepath.EvalSymlinks(sock[:strings.LastIndex(sock, "/")]); err == nil {
		sock = filepath.Join(resolved, "hero-x")
	}
	if present {
		if err := os.WriteFile(sock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// "<sock>" in finalMsg stands for this run's socket path.
	finalMsg = strings.ReplaceAll(finalMsg, "<sock>", sock)
	callsFile := filepath.Join(dir, "calls")
	script := `scratch=$1; calls=$2; sock=$4; cnt=$2.count; tmux_server=hero-x; daemon_pid=""
daemon_alive() { return 1; }
bounded() { limit=$1; shift; echo "$limit $*" >>"$calls"
  if [[ "$*" == *list-sessions* ]]; then
    n=$(cat "$cnt" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$cnt"
    if ((n == 1)); then
      if [[ "$LIST_RC" == 1 ]]; then echo "no server running on $sock" >&2; fi
      return "$LIST_RC"
    fi
    if [[ -n "$FINAL_MSG" ]]; then echo "$FINAL_MSG" >&2; fi
    return "$FINAL_RC"
  fi
  if [[ "$*" == *kill-server* && "$KILL_MOVES" == 1 ]]; then mv "$sock" "$sock.gone"; fi
  return 0; }
. "$3"
(exit 0)
cleanup`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", link, callsFile, lib, sock)
	cmd.Env = append(os.Environ(), "LIST_RC="+listRC, "KILL_MOVES="+map[bool]string{true: "1", false: "0"}[killMoves], "FINAL_RC="+finalRC, "FINAL_MSG="+finalMsg)
	cmd.WaitDelay = 2 * time.Second
	b, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Errorf("cleanup-timeout: cleanup did not end within the test's 20 s deadline; output %q", string(b))
	}
	if err != nil {
		code = -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	raw, _ := os.ReadFile(callsFile)
	return code, strings.ReplaceAll(string(b), dir, "<scratch>"), string(raw)
}

// A server counts as gone only when a list-sessions after kill-server returns 1
// and says "no server running on <this run's socket path>" or "error connecting
// to <this run's socket path> (No such file or directory)". tmux's client
// returns 1 for that and for every other failure to connect, so the status
// alone, or the socket file (which tmux leaves behind), proves nothing.
func TestHeroCleanupProvesTheTmuxServerIsGone(t *testing.T) {
	const gone = "no server running on <sock>"
	t.Run("a stale socket file and the no-server answer on this run's path is clean", func(t *testing.T) {
		code, out, calls := runCleanupFinal(t, "1", true, false, "1", gone)
		if code != 0 || !strings.Contains(out, "clean teardown") || !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-final-gone: want exit 0, a clean teardown and a kill-server, got %d, %q, calls %q", code, out, calls)
		}
	})
	t.Run("no socket file and the missing-file answer on this run's path is clean", func(t *testing.T) {
		code, out, _ := runCleanupFinal(t, "1", false, false, "1", "error connecting to <sock> (No such file or directory)")
		if code != 0 || !strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-final-enoent: tmux prints this when the socket file is absent, which proves the server is gone; want exit 0 and a clean teardown, got %d, %q", code, out)
		}
	})
	for _, c := range []struct {
		name, rc, msg, want string
	}{
		{"the no-server answer on a different path", "1", "no server running on /somewhere/else/tmux-0/other", "/somewhere/else"},
		{"an error connecting", "1", "error connecting to <sock> (Permission denied)", "Permission denied"},
		{"the no-server answer for the same server name under another directory", "1", "no server running on /somewhere/else/tmux-0/hero-x", "/somewhere/else"},
		{"the missing-file answer for the same server name under another directory", "1", "error connecting to /somewhere/else/tmux-0/hero-x (No such file or directory)", "/somewhere/else"},
		{"the missing-file answer on a different path", "1", "error connecting to /somewhere/else/tmux-0/other (No such file or directory)", "/somewhere/else"},
		{"a status of 0, a server still answering", "0", "", ""},
		{"a check that times out", "124", "", ""},
		{"a status of 1 with no message", "1", "", ""},
		{"another status", "126", "", ""},
	} {
		t.Run("the final check says "+c.name+" and the run fails", func(t *testing.T) {
			code, out, calls := runCleanupFinal(t, "1", true, true, c.rc, c.msg)
			if code == 0 || strings.Contains(out, "clean teardown") {
				t.Errorf("cleanup-final-%s: want a non-zero exit and no clean teardown, got %d, %q", c.rc, code, out)
			}
			if !strings.Contains(calls, "kill-server") {
				t.Errorf("cleanup-final-kill: want a kill-server call; calls %q", calls)
			}
			if c.want != "" && !strings.Contains(out, c.want) {
				t.Errorf("cleanup-final-stderr: the failure must print the stderr it read (%q); output %q", c.want, out)
			}
		})
	}
	t.Run("a server found by the first check fails the run even when the final answer is no server", func(t *testing.T) {
		code, out, _ := runCleanupFinal(t, "0", true, true, "1", gone)
		if code == 0 || strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-found: a server with sessions fails the run even when kill-server ends it, got %d, %q", code, out)
		}
	})
}

// The comment above the tmux check says what the status means. A reachable
// server with no sessions returns 0 (tmux 3.5a), and 1 is every failure to
// connect, so the comment may not say that 1 means "no sessions".
func heroTmuxCommentProblems(text string) []string {
	i := strings.Index(text, `list-sessions >/dev/null 2>&1 || tmux_rc=$?`)
	if i < 0 {
		return []string{"the script has no tmux check that sets tmux_rc"}
	}
	i = strings.LastIndex(text[:i], "\n") + 1 // the start of the line that holds the check
	var comment []string
	for _, line := range reverseLines(text[:i]) {
		l := strings.TrimSpace(line)
		if !strings.HasPrefix(l, "#") {
			break
		}
		comment = append([]string{strings.TrimSpace(strings.TrimPrefix(l, "#"))}, comment...)
	}
	c := strings.Join(comment, " ")
	var p []string
	if regexp.MustCompile(`(?i)\b1\b[^.]*no sessions`).MatchString(c) {
		p = append(p, "the comment on the tmux check says a status of 1 means the server has no sessions: "+strconv.Quote(c))
	}
	if !regexp.MustCompile(`(?i)no sessions[^.]*\b0\b|\b0\b[^.]*no sessions`).MatchString(c) {
		p = append(p, "the comment on the tmux check does not say that a reachable server with no sessions returns 0: "+strconv.Quote(c))
	}
	if !regexp.MustCompile(`(?i)\b1\b[^.]*(fail|connect|any other)`).MatchString(c) {
		p = append(p, "the comment on the tmux check does not say that 1 is any failure to connect, which does not prove the server is gone: "+strconv.Quote(c))
	}
	return p
}

func reverseLines(s string) []string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return lines
}

func TestHeroTmuxCheckCommentSaysWhatTheStatusMeans(t *testing.T) {
	for _, p := range heroTmuxCommentProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroTmuxCommentReaderReadsWhatItClaims(t *testing.T) {
	check := "bounded 10 t -L x list-sessions >/dev/null 2>&1 || tmux_rc=$?\n"
	for _, c := range []struct {
		name string
		text string
		bad  bool
	}{
		{"a comment that names 0 and 1", "# A reachable server with no sessions returns 0; 1 is any failure to connect,\n# so it does not prove the server is gone.\n" + check, false},
		{"the old comment", "# 1: the server has no sessions or is gone, and nothing more is done.\n" + check, true},
		{"no comment", check, true},
		{"no check", "echo hi\n", true},
	} {
		if got := heroTmuxCommentProblems(c.text); (len(got) > 0) != c.bad {
			t.Errorf("%s: problems %q, bad = %v", c.name, got, c.bad)
		}
	}
}

// heroDirectCallProblems lists the calls of work, kill or shift that do not go
// through shown. A shown line is printed from the arguments of the call it runs,
// and a direct call beside a printed line would let the two differ.
func heroDirectCallProblems(text string) []string {
	var p []string
	direct := regexp.MustCompile(`\bbounded\s+\S+\s+m\s+(work|kill|shift)\b|\bm\s+(work|kill|shift)\b`)
	inShown := false
	for i, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "shown() {"):
			inShown = true
		case inShown && line == "}":
			inShown = false
		}
		if inShown || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if direct.MatchString(line) {
			p = append(p, fmt.Sprintf("script line %d calls work, kill or shift without shown: %s", i+1, strings.TrimSpace(line)))
		}
	}
	return p
}

func TestHeroRunsItsVerbsOnlyThroughShown(t *testing.T) {
	for _, p := range heroDirectCallProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroDirectCallReaderReadsWhatItClaims(t *testing.T) {
	good := "shown() {\n  echo \"\\$ marvel $*\"\n  bounded \"$limit\" m \"$@\"\n}\nshown 30 kill demo/crew-worker-g1-1\n"
	for _, c := range []struct {
		name string
		text string
		bad  bool
	}{
		{"calls through shown", good, false},
		{"a direct kill", good + "bounded 30 m kill demo/crew-worker-g1-1\n", true},
		{"a direct shift", good + "bounded 60 m shift demo/crew >/dev/null\n", true},
		{"a direct work in a pipe", good + "out=$(bounded 30 m work examples/tour.toml | cat)\n", true},
		{"reap and get are not verbs of the story", good + "bounded 5 m reap\nbounded 5 m get sessions\n", false},
		{"a comment", good + "# bounded 30 m kill x\n", false},
	} {
		if got := heroDirectCallProblems(c.text); (len(got) > 0) != c.bad {
			t.Errorf("%s: problems %q, bad = %v", c.name, got, c.bad)
		}
	}
}

// The check after kill-server is bounded like the first one: a tmux client that
// hangs there must not hang the cleanup.
func TestHeroFinalTmuxCheckIsBounded(t *testing.T) {
	_, _, calls := runCleanupFinal(t, "1", true, false, "1", "no server running on <sock>")
	var checks []string
	for _, l := range strings.Split(calls, "\n") {
		if strings.Contains(l, "list-sessions") {
			checks = append(checks, l)
		}
	}
	if len(checks) < 2 {
		t.Fatalf("cleanup-final-bound: want a list-sessions after kill-server, calls %q", calls)
	}
	f := strings.Fields(checks[len(checks)-1])
	limit, err := strconv.Atoi(f[0])
	if err != nil || limit < 1 || limit > 10 {
		t.Errorf("cleanup-final-limit: the list-sessions after kill-server runs with limit %q, want 1 to 10 s: %q", f[0], checks[len(checks)-1])
	}
}
