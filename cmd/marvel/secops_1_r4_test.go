package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Round 4 of reel 1 (review of marvel#1811). Each readiness try cancels the
// killer it arms, and the two commands typed in view run under a deadline that
// ends them before the tape types the next line.

// secops1Stubs writes each file under dir with mode 0755.
func secops1Stubs(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// secops1Alive returns the pids listed in the file that still run, and ends them.
func secops1Alive(t *testing.T, pidfile string) (recorded int, alive []int) {
	t.Helper()
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		return 0, nil
	}
	for _, f := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		recorded++
		running := true
		for range 10 {
			if syscall.Kill(pid, 0) != nil {
				running = false
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if running {
			alive = append(alive, pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	return recorded, alive
}

// A killer left armed after its reap has answered sends KILL five seconds later
// to whatever holds that pid by then.
func TestSecops1TapeReapTryCancelsItsKiller(t *testing.T) {
	t.Parallel()
	_, _, typed := secops1TapeCleanup(t)
	i := secops1IndexOf(typed, "marvel reap")
	if i < 0 {
		t.Fatal("secops1.tape types no wait loop on marvel reap")
	}
	dir := t.TempDir()
	killers := filepath.Join(dir, "killers")
	secops1Stubs(t, dir, map[string]string{
		// The second call answers. Each call takes long enough for the killer
		// beside it to start its sleep.
		"marvel": `#!/bin/bash
/bin/sleep 0.5
n=$(cat "$COUNT" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$COUNT"
((n >= 2))
`,
		// The killer is the shell that waits on `sleep 5`.
		"sleep": `#!/bin/bash
[[ "$1" != 5 ]] || echo "$PPID" >>"$KILLERS"
exec /bin/sleep "$@"
`,
	})
	list := filepath.Join(dir, "alive")
	probe := `; echo reached; for p in $(cat "$KILLERS"); do kill -0 "$p" 2>/dev/null && echo "$p" >>"$ALIVE"; done; true`
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", typed[i]+probe, "x")
	cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin", "COUNT="+filepath.Join(dir, "count"), "KILLERS="+killers, "ALIVE="+list)
	cmd.WaitDelay = 8 * time.Second
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "reached") {
		t.Fatalf("reap-killer-control: a daemon that answers on the second call must let the line go on, got %q", out)
	}
	recorded, _ := secops1Alive(t, killers)
	if recorded == 0 {
		t.Fatal("reap-killer-control: no killer was seen, so nothing was checked")
	}
	if raw, err := os.ReadFile(list); err == nil {
		t.Errorf("reap-killer-cancel: killers still armed after their reap answered: %q, want each one cancelled and reaped", strings.Fields(string(raw)))
	}
}

// secops1SleepAfter adds up the Sleep lines that follow the line typing cmd in
// view, up to the next Type or Hide.
func secops1SleepAfter(t *testing.T, tape, cmd string) time.Duration {
	t.Helper()
	_, rest, ok := strings.Cut(tape, `Type "`+cmd+`" Enter`)
	if !ok {
		t.Fatalf("secops1.tape does not type %q in view", cmd)
	}
	var block []string
	for _, line := range strings.Split(rest, "\n") {
		if line == "Hide" || strings.HasPrefix(line, "Type") {
			break
		}
		block = append(block, line)
	}
	return secops1SleepTotal(strings.Join(block, "\n"))
}

// secops1Pane runs input in a shell started as the reel's pane is: the tape's
// own line writes the rc file from a directory holding the repository's scripts,
// with the stand-ins in place of marvel and of the files given.
func secops1Pane(t *testing.T, files map[string]string, input string) (out string, took, held time.Duration, dir string) {
	t.Helper()
	_, _, typed := secops1TapeCleanup(t)
	i := secops1IndexOf(typed, `>"$TAPE_SCRATCH/rc"`)
	if i < 0 {
		t.Fatal("secops1.tape types no line that writes the pane's rc file")
	}
	dir = t.TempDir()
	scripts, err := filepath.Glob(filepath.Join("..", "..", "scripts", "*.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range scripts {
		body, err := os.ReadFile(s)
		if err != nil {
			t.Fatal(err)
		}
		secops1Stubs(t, dir, map[string]string{"scripts/" + filepath.Base(s): string(body)})
	}
	secops1Stubs(t, dir, files)
	env := append(os.Environ(), "PATH="+dir+"/bin:/usr/bin:/bin", "TAPE_SCRATCH="+dir, "HOME="+dir, "PIDS="+dir+"/pids")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	write := exec.CommandContext(ctx, "bash", "-c", typed[i], "x")
	write.Dir, write.Env = dir, env
	if b, err := write.CombinedOutput(); err != nil {
		t.Fatalf("write the rc file: %v: %s", err, b)
	}
	pane := exec.CommandContext(ctx, "bash", "--rcfile", filepath.Join(dir, "rc"), "--noprofile", "-i")
	pane.Dir, pane.Env = dir, env
	pane.Stdin = strings.NewReader(input)
	pane.WaitDelay = 2 * time.Second
	// held counts from when the first stand-in recorded its pid, so a pane that
	// is slow to start on a loaded host does not count against its deadline. The
	// upper bound on held therefore does not cover the time before that start.
	var started atomic.Int64
	done, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		for {
			if info, err := os.Stat(filepath.Join(dir, "pids")); err == nil && info.Size() > 0 {
				started.Store(time.Now().UnixNano())
				return
			}
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	began := time.Now()
	b, _ := pane.CombinedOutput()
	ended := time.Now()
	close(done)
	<-watched
	if at := started.Load(); at != 0 {
		held = ended.Sub(time.Unix(0, at))
	} else {
		// Without a start, held stays 0 and no upper limit on it can fail.
		t.Errorf("pane-start: no stand-in was seen to record its pid, so how long it held the pane is unknown; output %q", b)
	}
	return string(b), ended.Sub(began), held, dir
}

// secops1Hang ignores TERM, records its pid and runs for 100 s.
const secops1Hang = `#!/bin/bash
trap '' TERM
echo $$ >>"$PIDS"
end=$((SECONDS + 100))
while ((SECONDS < end)); do /bin/sleep 1; done
`

// secops1HangWithChild is secops1Hang with a child, `hang`, that does the same.
const secops1HangWithChild = `#!/bin/bash
trap '' TERM
echo $$ >>"$PIDS"
hang
`

func TestSecops1TapeWorkRunsUnderADeadline(t *testing.T) {
	t.Parallel()
	const cmd = "marvel work examples/secops.toml"
	limit := secops1SleepAfter(t, secops1Read(t, "docs", "media", "secops1.tape"), cmd)
	// The stand-in starts a child of its own; both ignore TERM.
	files := map[string]string{
		"bin/marvel": secops1HangWithChild,
		"bin/hang":   secops1Hang,
	}
	out, took, held, dir := secops1Pane(t, files, cmd+"\necho went-on-$((40+2))\nexit\n")
	if !strings.Contains(out, "went-on-42") || held > limit+2*time.Second {
		t.Errorf("work-deadline: a %q that never returns held the pane for %s; it must be ended within the %s the tape sleeps after it, output %q", cmd, held.Round(time.Second), limit, out)
	}
	if took < limit/2 {
		t.Errorf("work-waits: marvel work was ended after %s of a %s slot; a healthy call needs time to answer", took.Round(time.Second), limit)
	}
	recorded, alive := secops1Alive(t, filepath.Join(dir, "pids"))
	if recorded != 2 || len(alive) != 0 {
		t.Errorf("work-gone: want the hung stand-in and its child both ended with KILL; recorded %d, still running %v", recorded, alive)
	}
}

func TestSecops1TapeDriverRunsUnderADeadline(t *testing.T) {
	t.Parallel()
	const cmd = "scripts/secops-reel.sh 1"
	limit := secops1SleepAfter(t, secops1Read(t, "docs", "media", "secops1.tape"), cmd)
	// The driver starts a child of its own; both ignore TERM. The line before it
	// answers at once, and the one after it outlives no deadline of its own.
	files := map[string]string{
		"bin/marvel":     "#!/bin/bash\nexit 0\n",
		"bin/hang":       secops1Hang,
		cmd[:len(cmd)-2]: secops1HangWithChild,
	}
	input := "marvel work examples/secops.toml\n" + cmd + "\necho went-on-$((40+2))\nexit\n"
	out, took, held, dir := secops1Pane(t, files, input)
	if !strings.Contains(out, "went-on-42") || held > limit+2*time.Second {
		t.Errorf("driver-deadline: a driver that never returns held the pane for %s; it must be ended within the %s the tape sleeps after it, output %q", held.Round(time.Second), limit, out)
	}
	if took < limit/2 {
		t.Errorf("driver-waits: the driver was ended after %s of a %s slot; the deadline of the line before must not carry over", took.Round(time.Second), limit)
	}
	recorded, alive := secops1Alive(t, filepath.Join(dir, "pids"))
	if recorded != 2 || len(alive) != 0 {
		t.Errorf("driver-gone: want the hung driver and its child both ended with KILL; recorded %d, still running %v", recorded, alive)
	}
}
