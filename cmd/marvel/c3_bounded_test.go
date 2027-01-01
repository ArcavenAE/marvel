package main

import (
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
	// "slow to start" stands for a loaded host: the stub takes longer than
	// bounded's limit to record its pid (marvel#1689).
	for name, delay := range map[string]string{"prompt": "", "slow to start": "sleep 3\n"} {
		t.Run(name, func(t *testing.T) { c3BoundedEndsMarvel(t, delay) })
	}
}

func c3BoundedEndsMarvel(t *testing.T, delay string) {
	t.Helper()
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
	stub := "#!/bin/sh\n" + delay + "echo $$ >\"" + pidFile + "\"\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "bin", "marvel"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	prog := "set -euo pipefail\n" +
		"scratch=" + dir + "\nsock=" + dir + "/m.sock\n" +
		"clean_env=(env -i \"PATH=$PATH\")\n" +
		// bounded's clock starts when the stub has recorded its pid, not when
		// bounded is called. With SECONDS unset it is a plain variable that only
		// this stand-in sleep advances, so a stub that starts late is not ended
		// before there is a pid to check.
		"unset SECONDS\nSECONDS=0\n" +
		"sleep() { if [[ -s " + pidFile + " ]]; then SECONDS=$((SECONDS + 1)); fi; command sleep 0.02; }\n" +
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

// bounded never gives up before its limit has passed. SECONDS counts whole
// seconds and the first tick can come right after the call, so ending a command
// takes limit+1 ticks; with limit ticks a command started late in a second was
// ended almost at once, too soon for the stub above to record its pid
// (marvel#1689). The test owns the clock: once SECONDS is unset it is a plain
// variable, and the stand-in sleep that bounded calls is what advances it, one
// tick at a time, so no load on the host changes the result.
func TestC3BoundedNeverEndsShortOfItsLimit(t *testing.T) {
	bounded, ok := c3Func(readC3Script(t), "bounded")
	if !ok {
		t.Fatal("scripts/c3-transcript.sh does not define bounded() as a top-level function")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash is needed to run the script's own helpers: %v", err)
	}
	for _, limit := range []int{1, 5} {
		prog := "set -euo pipefail\nunset SECONDS\nSECONDS=100\n" +
			"sleep() { SECONDS=$((SECONDS + 1)); }\n" + bounded +
			"rc=0\nbounded " + strconv.Itoa(limit) + " /bin/sleep 10 2>/dev/null || rc=$?\n" +
			"echo \"rc=$rc ticks=$((SECONDS - 100))\"\n"

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, bash, "-c", prog)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("bounded %d did not run: %v\n%s", limit, err, out)
		}
		want := "rc=124 ticks=" + strconv.Itoa(limit+1)
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("bounded %d: %q, want %q: it must not end a command before SECONDS has ticked %d times", limit, got, want, limit+1)
		}
	}
}
