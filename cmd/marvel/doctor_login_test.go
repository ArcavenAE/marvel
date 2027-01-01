package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/paths"
)

// loginSecret stands for what a status command can print about an account. No
// doctor line may carry it.
const loginSecret = "FIXTURE-ACCOUNT@example.test"

// fakeHarness writes a harness stub into dir. It appends the arguments it was
// called with to <name>.args, then runs body.
func fakeHarness(t *testing.T, dir, name, body string) {
	t.Helper()
	script := "#!/bin/sh\necho \"$*\" >>'" + filepath.Join(dir, name+".args") + "'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func askedWith(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name+".args"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// loginDoctor runs doctor over one role per command, with the harness programs
// found in dir and run by the runner doctor uses on a real host.
func loginDoctor(t *testing.T, dir string, commands ...string) (string, int) {
	t.Helper()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv(paths.HomeEnv, shortHome(t))
	host, err := hostDoctorInput(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	in := fakeHost(t)
	stubs := in.Run
	found := in.LookPath
	in.LookPath = func(name string) (string, error) {
		// tmux and nats-server stay the fake host's. A harness is found only
		// if the test put it in dir.
		if name == "tmux" || name == "nats-server" {
			return found(name)
		}
		return host.LookPath(name)
	}
	in.Run = func(name string, args ...string) (string, error) {
		if filepath.Dir(name) == dir {
			return host.Run(name, args...)
		}
		return stubs(name, args...)
	}
	roles := make([]api.ManifestRole, 0, len(commands))
	for _, c := range commands {
		roles = append(roles, api.ManifestRole{Name: c, Runtime: api.ManifestRuntime{Command: c}})
	}
	in.Manifest = &api.Manifest{Teams: []api.ManifestTeam{{Name: "t", Roles: roles}}}
	return doctorRun(in)
}

// Each harness with a status command reads as logged in, logged out or unknown.
// Output doctor cannot read is unknown, never logged in.
func TestDoctorLoginStatePerHarness(t *testing.T) {
	say := func(text, code string) string {
		return "printf '%s\\n' \"" + text + "\" >&2\nexit " + code
	}
	cases := []struct {
		harness, args, name, body, status, want string
	}{
		{"claude", "auth status", "in", say(`{\"loggedIn\": true, \"email\": \"`+loginSecret+`\"}`, "0"), "PASS", "not checked with the vendor"},
		{"claude", "auth status", "out", say(`{\"loggedIn\": false}`, "1"), "FAIL", "claude auth login"},
		{"claude", "auth status", "crashed", say("panic: "+loginSecret, "1"), "WARN", "unknown"},
		{"claude", "auth status", "garbage on exit 0", say("hello "+loginSecret, "0"), "WARN", "unknown"},
		{"claude", "auth status", "fragment in other text", say(`hint: expected {\"loggedIn\": true} from `+loginSecret, "0"), "WARN", "unknown"},
		{"codex", "login status", "in", say("Logged in using ChatGPT "+loginSecret, "0"), "PASS", "not checked with the vendor"},
		{"codex", "login status", "out", say("Not logged in", "1"), "FAIL", "codex login"},
		{"codex", "login status", "error", say("Error checking login status: "+loginSecret, "1"), "WARN", "unknown"},
		{"codex", "login status", "garbage on exit 0", say("hello", "0"), "WARN", "unknown"},
		{"freehand", "status", "in", say("Signed in with ChatGPT as "+loginSecret, "0"), "PASS", "not checked with the vendor"},
		{"freehand", "status", "saved key", say("Not signed in with ChatGPT.\nAPI key OPENAI_API_KEY: saved", "0"), "PASS", "not checked with the vendor"},
		{"freehand", "status", "key only in the environment", say("Not signed in with ChatGPT.\nAPI key OPENAI_API_KEY: environment", "0"), "WARN", "unknown"},
		{"freehand", "status", "copilot only", say("Not signed in with ChatGPT.\nNo API keys.\nGitHub Copilot: configured", "0"), "WARN", "unknown"},
		{"freehand", "status", "out", say("Not signed in with ChatGPT.\nNo API keys.", "1"), "FAIL", "freehand login"},
		{"freehand", "status", "crashed", say("Traceback "+loginSecret, "1"), "WARN", "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.harness+"/"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fakeHarness(t, dir, tc.harness, tc.body)
			out, failed := loginDoctor(t, dir, tc.harness)
			l := lineWith(out, "login "+tc.harness)
			// A failure's hint is on the fix line under it, not on the line.
			where := l
			if tc.status == "FAIL" {
				where = lineWith(out, "fix: log in with")
			}
			if !strings.HasPrefix(l, tc.status) || !strings.Contains(where, tc.want) {
				t.Errorf("login line = %q, want %s with %q\n%s", l, tc.status, tc.want, out)
			}
			wantFailed := 0
			if tc.status == "FAIL" {
				wantFailed = 1
			}
			if failed != wantFailed {
				t.Errorf("failed = %d, want %d\n%s", failed, wantFailed, out)
			}
			if got := askedWith(t, dir, tc.harness); got != tc.args {
				t.Errorf("%s was run with %q, want only %q", tc.harness, got, tc.args)
			}
			if strings.Contains(out, loginSecret) {
				t.Errorf("output carries the account from the status command:\n%s", out)
			}
		})
	}
}

// A harness with a status command and no binary is unknown.
func TestDoctorLoginMissingBinaryIsUnknown(t *testing.T) {
	for _, h := range []string{"claude", "codex", "opencode", "freehand"} {
		out, _ := loginDoctor(t, t.TempDir(), h)
		l := lineWith(out, "login "+h)
		if !strings.HasPrefix(l, "SKIP") || !strings.Contains(l, "unknown") {
			t.Errorf("login line = %q, want a SKIP that says unknown\n%s", l, out)
		}
	}
}

// A status command that hangs does not hang doctor, and reads as unknown.
func TestDoctorLoginTimeoutIsUnknown(t *testing.T) {
	dir := t.TempDir()
	fakeHarness(t, dir, "codex", "sleep 30\necho 'Logged in using ChatGPT'")
	start := time.Now()
	out, _ := loginDoctor(t, dir, "codex")
	if took := time.Since(start); took > 25*time.Second {
		t.Errorf("doctor waited %s on a hung status command", took.Round(time.Second))
	}
	if l := lineWith(out, "login codex"); !strings.HasPrefix(l, "WARN") || !strings.Contains(l, "unknown") {
		t.Errorf("login line = %q, want a WARN that says unknown\n%s", l, out)
	}
}

// The group kill does not reach every member at once. A status command whose
// child dies first can go on to print an answer and exit 0 before its own kill
// arrives. The limit fired while it was still running, so the answer is unknown
// whatever it then prints.
func TestDoctorLoginAnswerPrintedDuringTheKillIsATimeout(t *testing.T) {
	dir := t.TempDir()
	childFile := filepath.Join(dir, "child")
	fakeHarness(t, dir, "codex", "sleep 30 &\necho $! >'"+childFile+".tmp'\nmv '"+childFile+".tmp' '"+childFile+"'\nwait $!\necho 'Logged in using ChatGPT'")

	oldLimit, oldKill := doctorLimit, doctorKillGroup
	t.Cleanup(func() { doctorLimit, doctorKillGroup = oldLimit, oldKill })
	// The limit passes once the program has started its child.
	doctorLimit = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			for ctx.Err() == nil {
				if _, err := os.Stat(childFile); err == nil {
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		return ctx, cancel
	}
	// The kill takes the child first and the leader only after the leader has
	// exited on its own.
	doctorKillGroup = func(pid int) error {
		b, err := os.ReadFile(childFile)
		if err != nil {
			t.Error(err)
			return oldKill(pid)
		}
		child, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Error(err)
			return oldKill(pid)
		}
		_ = syscall.Kill(child, syscall.SIGKILL)
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			state, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
			if err != nil || strings.HasPrefix(strings.TrimSpace(string(state)), "Z") {
				return oldKill(pid)
			}
		}
		t.Error("the status command did not exit after its child was killed")
		return oldKill(pid)
	}

	out, _ := loginDoctor(t, dir, "codex")
	if l := lineWith(out, "login codex"); !strings.HasPrefix(l, "WARN") || !strings.Contains(l, "did not answer") {
		t.Errorf("login line = %q, want a WARN that says the command did not answer\n%s", l, out)
	}
}

// Goose and crush have no status command that only reads, so doctor runs
// nothing for them. This holds before the change and after it.
func TestDoctorLoginRunsNothingWithoutAStatusCommand(t *testing.T) {
	dir := t.TempDir()
	fakeHarness(t, dir, "goose", "exit 0")
	fakeHarness(t, dir, "crush", "exit 0")
	out, _ := loginDoctor(t, dir, "goose", "crush")
	for _, h := range []string{"goose", "crush"} {
		if got := askedWith(t, dir, h); got != "" {
			t.Errorf("%s was run with %q, want not run", h, got)
		}
	}
	if l := lineWith(out, "no known status command"); !strings.HasPrefix(l, "SKIP") {
		t.Errorf("login line = %q, want a SKIP\n%s", l, out)
	}
}

// opencode writes to disk on every command, and doctor writes nothing, so it is
// never run.
func TestDoctorLoginDoesNotRunOpencode(t *testing.T) {
	dir := t.TempDir()
	fakeHarness(t, dir, "opencode", "echo '2 credentials'")
	out, failed := loginDoctor(t, dir, "opencode")
	if got := askedWith(t, dir, "opencode"); got != "" {
		t.Errorf("opencode was run with %q, want not run", got)
	}
	if l := lineWith(out, "login opencode"); !strings.HasPrefix(l, "SKIP") || !strings.Contains(l, "not checked") || failed != 0 {
		t.Errorf("login line = %q, failed = %d, want a SKIP that says not checked\n%s", l, failed, out)
	}
}

// A slow tmux or nats-server is named as slow, not as broken.
func TestDoctorTimeoutOnAHostProgramNamesTheTimeout(t *testing.T) {
	for _, prog := range []string{"tmux", "nats-server"} {
		in := fakeHost(t)
		in.Clusters = []config.Cluster{{Name: "c", Bus: &config.Bus{Managed: true, Listen: "127.0.0.1:1"}}}
		rest := in.Run
		in.Run = func(name string, args ...string) (string, error) {
			if name == prog {
				return "", errDoctorTimeout
			}
			return rest(name, args...)
		}
		out, _ := doctorRun(in)
		if !strings.Contains(out, "did not answer within 10s") || strings.Contains(out, "reinstall") {
			t.Errorf("%s timed out, and doctor said:\n%s", prog, out)
		}
	}
}

// A status command that times out leaves no child of its own running.
func TestDoctorTimeoutKillsTheCommandsChildren(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	fakeHarness(t, dir, "codex", "sleep 30 &\necho $! >'"+pidFile+"'\nwait")
	loginDoctor(t, dir, "codex")
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the command's child %d outlived the timeout", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The help says what an unknown login does to the exit code.
func TestDoctorHelpSaysUnknownDoesNotFail(t *testing.T) {
	long := strings.Join(strings.Fields(doctorCmd().Long), " ")
	if !strings.Contains(long, "An unknown login does not fail") {
		t.Errorf("the help does not say that an unknown login does not fail:\n%s", long)
	}
}

// A program that exits on its own before the limit has answered, even when
// something it started holds its output past the limit. Zero or not, its exit is
// read, not called a timeout.
//
// The test says when the limit passes: once the program has exited and been
// waited for, while its output is still held. So a slow host cannot put the
// limit before the exit.
func TestDoctorLoginAnswerAtTheLimitIsNotATimeout(t *testing.T) {
	delay, limit := doctorWaitDelay, doctorLimit
	doctorWaitDelay = 4 * time.Second
	t.Cleanup(func() { doctorWaitDelay, doctorLimit = delay, limit })
	for name, tc := range map[string]struct{ text, code, status string }{
		"exit zero":    {"Logged in using ChatGPT", "0", "PASS"},
		"exit nonzero": {"Not logged in", "1", "FAIL"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "codex.pid")
			fakeHarness(t, dir, "codex", "echo $$ >'"+pidFile+"'\necho '"+tc.text+"'\nsleep 8 &\nexit "+tc.code)
			var passed bool
			doctorLimit = limitAfterExit(t, pidFile, &passed)
			out, _ := loginDoctor(t, dir, "codex")
			if !passed {
				t.Fatalf("the limit did not pass while the output was held, so nothing was shown\n%s", out)
			}
			if l := lineWith(out, "login codex"); !strings.HasPrefix(l, tc.status) {
				t.Errorf("login line = %q, want %s\n%s", l, tc.status, out)
			}
		})
	}
}

// limitAfterExit is a doctorLimit that passes once the program whose pid is in
// pidFile is gone, which it is only after runBounded has waited for it. passed
// reports that this happened before runBounded returned. The minute is only so a
// program that never exits cannot hang the test.
func limitAfterExit(t *testing.T, pidFile string, passed *bool) func() (context.Context, context.CancelFunc) {
	t.Helper()
	return func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		returned, watched := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(watched)
			for {
				select {
				case <-returned:
					return
				case <-time.After(10 * time.Millisecond):
				}
				b, err := os.ReadFile(pidFile)
				pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
				if err == nil && perr == nil && syscall.Kill(pid, 0) == syscall.ESRCH {
					select {
					case <-returned:
					default:
						*passed = true
						cancel()
					}
					return
				}
			}
		}()
		return ctx, func() {
			close(returned)
			<-watched
			cancel()
		}
	}
}

// The helper process for the interrupt test: it runs one program the way doctor
// does, until it is signaled. The script is passed after "--", since the test
// guard clears the environment.
func TestDoctorInterruptHelper(t *testing.T) {
	if flag.NArg() != 1 {
		t.Skip("only run as a helper process")
	}
	_, _ = runBounded("/bin/sh", flag.Arg(0))
}

// Interrupting doctor also stops the program it is waiting on.
func TestDoctorInterruptStopsTheCommandItRuns(t *testing.T) {
	for name, sig := range map[string]syscall.Signal{"interrupt": syscall.SIGINT, "terminate": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			if signal.Ignored(sig) {
				t.Skip("the test was started ignoring this signal")
			}
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "child.pid")
			script := filepath.Join(dir, "hang.sh")
			body := "sleep 8 &\necho $! >'" + pidFile + ".tmp'\nmv '" + pidFile + ".tmp' '" + pidFile + "'\nwait\n"
			if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			helper := exec.Command(os.Args[0], "-test.run=^TestDoctorInterruptHelper$", "-test.v", "--", script)
			var helperOut bytes.Buffer
			helper.Stdout, helper.Stderr = &helperOut, &helperOut
			if err := helper.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = helper.Wait(); close(done) }()
			t.Cleanup(func() { _ = helper.Process.Kill(); <-done })

			var pid int
			for end := time.Now().Add(5 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
				if b, err := os.ReadFile(pidFile); err == nil {
					pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
				}
				if time.Now().After(end) {
					_ = helper.Process.Kill()
					<-done
					t.Fatalf("the helper's program never started:\n%s", helperOut.String())
				}
			}
			if err := helper.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(3 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("the program's child %d outlived the signal", pid)
				}
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("the helper did not end after the signal")
			}
		})
	}
}

// Once a child has been waited for, its pid may belong to someone else, so
// nothing is signaled.
func TestDoctorCancelGroupSkipsAWaitedChild(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := cancelGroup(cmd.Process); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("cancelGroup after wait = %v, want os.ErrProcessDone", err)
	}
}
