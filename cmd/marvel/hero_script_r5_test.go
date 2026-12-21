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

// Round 5 of the hero transcript script (review of marvel#1809): tmux's client
// returns 1 both for "no server running" and for any other failure to connect,
// and the script sends its stderr to /dev/null, so a status of 1 does not prove
// the server is gone. Cleanup always runs kill-server and then confirms, with a
// bound, that this run's own -L socket file no longer exists. The script also
// runs work, kill and shift only through shown.

// runCleanupSocket runs the script's cleanup function with a tmux socket file
// that is present or absent at the start, and a kill-server that removes it or
// leaves it. The socket sits where tmux puts it for the run's TMUX_TMPDIR:
// $scratch/t/tmux-<uid>/<server>.
func runCleanupSocket(t *testing.T, listRC string, present, killMoves bool) (code int, out, calls string, took time.Duration) {
	t.Helper()
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	sockDir := filepath.Join(dir, "t", "tmux-"+strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "hero-x")
	if present {
		if err := os.WriteFile(sock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	callsFile := filepath.Join(dir, "calls")
	script := `scratch=$1; calls=$2; sock=$4; tmux_server=hero-x; daemon_pid=""
daemon_alive() { return 1; }
bounded() { shift; echo "$*" >>"$calls"
  if [[ "$*" == *list-sessions* ]]; then return "$LIST_RC"; fi
  if [[ "$*" == *kill-server* && "$KILL_MOVES" == 1 ]]; then mv "$sock" "$sock.gone"; fi
  return 0; }
. "$3"
(exit 0)
cleanup`
	// The deadline is the test's own: a cleanup that waits without a limit for the
	// socket is stopped here, and the run is reported as timed out.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", dir, callsFile, lib, sock)
	cmd.Env = append(os.Environ(), "LIST_RC="+listRC, "KILL_MOVES="+map[bool]string{true: "1", false: "0"}[killMoves])
	cmd.WaitDelay = 2 * time.Second
	start := time.Now()
	b, err := cmd.CombinedOutput()
	took = time.Since(start)
	if ctx.Err() != nil {
		t.Errorf("cleanup-timeout: cleanup did not end within the test's 20 s deadline, so its wait for the socket has no bound of its own; output %q", string(b))
	}
	if err != nil {
		code = -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	raw, _ := os.ReadFile(callsFile)
	return code, strings.ReplaceAll(string(b), dir, "<scratch>"), string(raw), took
}

func TestHeroCleanupProvesTheTmuxServerIsGone(t *testing.T) {
	t.Run("a status of 1 with the socket still there is not a clean teardown", func(t *testing.T) {
		code, out, calls, took := runCleanupSocket(t, "1", true, false)
		if !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-socket-kill: list-sessions returned 1 while the server's socket is still there, so cleanup must run kill-server; calls %q", calls)
		}
		if code == 0 || strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-socket-status: a socket that outlives kill-server must fail the run and not read as clean, got exit %d, output %q", code, out)
		}
		if !strings.Contains(out, "socket") {
			t.Errorf("cleanup-socket-message: want a line that names the socket that is still there; output %q", out)
		}
		// The wait for the socket is bounded: a socket that never goes away ends
		// the cleanup in about 3 s and fails it, and no longer than 8 s.
		if took > 8*time.Second {
			t.Errorf("cleanup-socket-bound: a socket that never goes away took %s to give up, want the script's own bound of a few seconds", took)
		}
	})
	t.Run("a status of 1 and no socket is clean, and kill-server still runs", func(t *testing.T) {
		code, out, calls, _ := runCleanupSocket(t, "1", false, false)
		if code != 0 || !strings.Contains(out, "clean teardown") || !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-socket-gone: want exit 0, a clean teardown and a kill-server, got %d, %q, calls %q", code, out, calls)
		}
	})
	t.Run("control: kill-server removes the socket, and the run still fails for the server it found", func(t *testing.T) {
		code, out, _, _ := runCleanupSocket(t, "0", true, true)
		if code == 0 || strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-socket-found: a server with sessions fails the run even when kill-server ends it, got %d, %q", code, out)
		}
		if strings.Contains(out, "socket is still") {
			t.Errorf("cleanup-socket-removed: the socket was removed, so no line may say it is still there; output %q", out)
		}
	})
	t.Run("a status of 1, the socket there, and kill-server that removes it, is clean", func(t *testing.T) {
		code, out, calls, _ := runCleanupSocket(t, "1", true, true)
		if code != 0 || !strings.Contains(out, "clean teardown") || !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-socket-ended: want exit 0 and a clean teardown once kill-server removed the socket, got %d, %q, calls %q", code, out, calls)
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
