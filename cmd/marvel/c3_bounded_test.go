package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scripts/c3-transcript.sh waits for the scratch daemon with `bounded 5 <helper>
// reap`. bounded puts the helper in the background and, when its time runs out,
// sends TERM to the pid the background job has. That pid has to be marvel's own.
// A helper that wraps its exec in parentheses is a subshell that forks marvel one
// level down, so the TERM ends the subshell and marvel keeps running against the
// scratch socket, one more for each pass of the wait (review r1 of marvel#1648,
// finding 1). E1 and M3 define their helper without parentheses for this reason.

var c3BoundedReap = regexp.MustCompile(`(?m)^\s*until\s+bounded\s+[0-9]+\s+(\w+)\s+reap\b`)

// c3Func returns the text of a top-level shell function defined as `name() {`
// at the start of a line and closed by a `}` at the start of a line.
func c3Func(script, name string) (string, bool) {
	re := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `\(\) \{\n.*?^\}\n`)
	m := re.FindString(script)
	return m, m != ""
}

// c3WaitHelper returns the helper the daemon wait runs under bounded.
func c3WaitHelper(t *testing.T, script string) string {
	t.Helper()
	m := c3BoundedReap.FindStringSubmatch(script)
	if m == nil {
		t.Fatal("scripts/c3-transcript.sh has no `until bounded <n> <helper> reap` wait, so there is no helper to read")
	}
	return m[1]
}

// The helper bounded backgrounds has no subshell around its exec, so the pid
// bounded signals is marvel's own after the exec.
func TestC3WaitHelperExecsMarvelWithoutASubshell(t *testing.T) {
	script := readC3Script(t)
	name := c3WaitHelper(t, script)
	body, ok := c3Func(script, name)
	if !ok {
		t.Fatalf("scripts/c3-transcript.sh does not define %s() as a top-level function", name)
	}
	if !strings.Contains(c3Code(body), "exec ") {
		t.Errorf("%s does not exec marvel, so the pid bounded signals is a shell's", name)
	}
	for _, line := range strings.Split(c3Code(body), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "(") {
			t.Errorf("%s runs marvel in a subshell (%q): bounded would signal the subshell and leave marvel running", name, strings.TrimSpace(line))
		}
	}
}

// The behaviour that matters: when bounded gives up on its command, the stand-in
// marvel it ran is gone. The test takes bounded and the daemon-wait helper from
// the script as written, points them at a stub marvel that records its pid and
// sleeps, and checks that pid after bounded returns 124.
func TestC3BoundedEndsMarvelItselfWhenItsTimeRunsOut(t *testing.T) {
	script := readC3Script(t)
	name := c3WaitHelper(t, script)
	helper, ok := c3Func(script, name)
	if !ok {
		t.Fatalf("scripts/c3-transcript.sh does not define %s() as a top-level function", name)
	}
	bounded, ok := c3Func(script, "bounded")
	if !ok {
		t.Fatal("scripts/c3-transcript.sh does not define bounded() as a top-level function")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash is needed to run the script's own helpers: %v", err)
	}

	dir := t.TempDir()
	for _, d := range []string{"bin", "w"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pidFile := filepath.Join(dir, "pid")
	stub := "#!/bin/sh\necho $$ >\"" + pidFile + "\"\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "bin", "marvel"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	prog := "set -euo pipefail\n" +
		"scratch=" + dir + "\nsock=" + dir + "/m.sock\n" +
		"clean_env=(env -i \"PATH=$PATH\")\n" +
		helper + bounded +
		"rc=0\nbounded 1 " + name + " reap || rc=$?\necho \"rc=$rc\"\n"

	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The output goes to a file and not a pipe: a marvel that outlives bounded
	// would hold a pipe open, and the read would wait for it to end.
	outFile := filepath.Join(dir, "out")
	f, err := os.Create(outFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	cmd := exec.CommandContext(ctx, bash, "-c", prog)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	cmd.Stdout, cmd.Stderr = f, f
	runErr := cmd.Run()
	out, _ := os.ReadFile(outFile)
	if runErr != nil {
		t.Fatalf("the script's helpers did not run: %v\n%s", runErr, out)
	}
	if !strings.Contains(string(out), "rc=124") {
		t.Fatalf("bounded did not return 124 when its time ran out:\n%s", out)
	}

	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the stub marvel never recorded its pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("the stub marvel's pid file holds %q", data)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("marvel (pid %d) is still running after bounded gave up on it: the TERM went to a shell that was not marvel", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// bounded never gives up before its limit has passed. It counts whole SECONDS,
// so a deadline of SECONDS+limit expires up to a second early, and a command
// started late in a second is ended almost at once: too soon for the stub in
// the test above to record its pid (marvel#1689). The program waits for
// SECONDS to tick and then most of a second more, so the call always starts
// late in a second.
func TestC3BoundedNeverEndsShortOfItsLimit(t *testing.T) {
	bounded, ok := c3Func(readC3Script(t), "bounded")
	if !ok {
		t.Fatal("scripts/c3-transcript.sh does not define bounded() as a top-level function")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash is needed to run the script's own helpers: %v", err)
	}
	prog := "set -euo pipefail\n" + bounded +
		"s=$SECONDS; while ((SECONDS == s)); do :; done\nsleep 0.9\n" +
		"echo start\nrc=0\nbounded 1 sleep 10 2>/dev/null || rc=$?\necho \"rc=$rc\"\n"

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bash, "-c", prog)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	if !lines.Scan() || lines.Text() != "start" {
		t.Fatalf("the program printed %q, want start", lines.Text())
	}
	start := time.Now()
	if !lines.Scan() || lines.Text() != "rc=124" {
		t.Fatalf("the program printed %q, want rc=124", lines.Text())
	}
	took := time.Since(start)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	// The margin covers the delay in reading the start line.
	if took < 900*time.Millisecond {
		t.Errorf("bounded 1 gave up after %v, before its limit of 1s had passed", took.Round(10*time.Millisecond))
	}
}
