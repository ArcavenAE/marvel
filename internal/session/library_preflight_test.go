package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
)

// checkHost is a library host that also allows pre-flight programs.
type checkHost struct {
	*libHost
	checks []config.AllowedCheck
	max    time.Duration
}

func (h *checkHost) Checks() ([]config.AllowedCheck, time.Duration, error) {
	return h.checks, h.max, nil
}

// preBus is an authenticated bus whose URL carries a user and password.
type preBus struct{ roleBus }

func (preBus) URL() string { return "nats://urluser:url-secret-5a@127.0.0.1:4222" }

type preFixture struct {
	mgr  *Manager
	host *checkHost
	// stub is the allowed program; out is where it writes what it was given.
	stub, out string
}

// writeStub writes a program that records its environment and arguments, then
// runs body.
func writeStub(t *testing.T, path, out, body string) {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\n/usr/bin/env > '%s/env'\nprintf '%%s\\n' \"$@\" > '%s/args'\n%s\n", out, out, body)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// preflightFixture is launchFixture with a recipe that names a check: the
// host's tool "check", a stub that runs body.
func preflightFixture(t *testing.T, body, timeout string) *preFixture {
	t.Helper()
	mgr, host, _ := launchFixture(t)
	f := &preFixture{mgr: mgr, out: t.TempDir()}
	f.stub = filepath.Join(t.TempDir(), "check")
	writeStub(t, f.stub, f.out, body)
	host.tools["check"] = f.stub
	f.host = &checkHost{libHost: host, checks: []config.AllowedCheck{{Path: f.stub}}, max: 5 * time.Minute}
	mgr.Libraries = f.host
	rerecipe(t, host, launchRecipe+preflightTable("tool:check", timeout))
	return f
}

func preflightTable(program, timeout string) string {
	table := fmt.Sprintf("\n[preflight]\ncommand = [%q, \"--user\", \"{param:scope}\"]\n", program)
	if timeout != "" {
		table += fmt.Sprintf("timeout = %q\n", timeout)
	}
	return table
}

// loadedStartLimit is the limit for a check whose test is not about the limit:
// on a loaded host a real start can take more than 5 s (aae-orc-fhx11).
const loadedStartLimit = "30s"

// tried asks for the builder until its check has answered. It waits longer than
// loadedStartLimit, so the check's own limit is what ends a slow one.
func tried(t *testing.T, mgr *Manager) error {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		err := mgr.Create(builderSession())
		if err == nil || !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *preFixture) read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.out, name))
	if err != nil {
		t.Fatalf("the pre-flight command did not run: %v", err)
	}
	return string(data)
}

func (f *preFixture) notRun(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.out, "args")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused pre-flight command was run (stat: %v)", err)
	}
}

func (f *preFixture) env(t *testing.T) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, line := range strings.Split(f.read(t, "env"), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}
	return got
}

// A listed program runs with the recipe's arguments expanded, and the seat
// starts when it exits 0. A link on the list is followed.
func TestPreflightListedCommandRunsAndTheRoleStarts(t *testing.T) {
	for name, link := range map[string]bool{"a file": false, "a link": true} {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, "exit 0", loadedStartLimit)
			if link {
				l := filepath.Join(t.TempDir(), "check-link")
				if err := os.Symlink(f.stub, l); err != nil {
					t.Fatal(err)
				}
				f.host.tools["check"], f.host.checks[0].Path = l, l
			}
			mustStart(t, tried(t, f.mgr))
			if got, want := f.read(t, "args"), "--user\n"+scopeValue+"\n"; got != want {
				t.Errorf("the command got %q, want %q", got, want)
			}
		})
	}
}

// Only a listed program runs, compared by its whole path.
func TestPreflightUnlistedCommandIsRefusedAndNotRun(t *testing.T) {
	cases := map[string]func(t *testing.T, f *preFixture){
		"not listed": func(_ *testing.T, f *preFixture) { f.host.checks[0].Path = "/opt/acme/bin/other" },
		"empty list": func(_ *testing.T, f *preFixture) { f.host.checks = nil },
		"no list":    func(_ *testing.T, f *preFixture) { f.mgr.Libraries = f.host.libHost },
		"relative":   func(_ *testing.T, f *preFixture) { f.host.tools["check"], f.host.checks[0].Path = "check", "check" },
		"same name, other folder": func(t *testing.T, f *preFixture) {
			f.host.checks[0].Path = filepath.Join(t.TempDir(), "check")
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, "exit 0", loadedStartLimit)
			breakIt(t, f)
			err := tried(t, f.mgr)
			if name == "relative" {
				wantRefused(t, err, "check")
			} else {
				wantRefused(t, err, "allowed checks")
			}
			f.notRun(t)
		})
	}
}

// A program another user could replace is not run, listed or not.
func TestPreflightUnsafeFileIsRefused(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	if err := os.Chmod(f.stub, 0o777); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, tried(t, f.mgr), "writable")
	f.notRun(t)
}

// The command gets the session's name and the bus settings the launch builds,
// and nothing of the daemon's own environment.
func TestPreflightGetsTheSessionAndBusSettings(t *testing.T) {
	t.Setenv("DAEMON_ONLY_MARKER", "daemon-env-91")
	f := preflightFixture(t, `[ -n "$MARVEL_SESSION" ] && [ -n "$NATS_URL" ] || exit 2`, loadedStartLimit)
	f.mgr.Bus = preBus{}
	f.mgr.SocketPath = "/tmp/marvel-preflight.sock"
	mustStart(t, tried(t, f.mgr))
	env := f.env(t)
	for k, want := range map[string]string{
		"MARVEL_SESSION": "squad-builder-g1-0", "MARVEL_TEAM": "squad", "MARVEL_ROLE": "builder",
		"MARVEL_WORKSPACE": "acme", "DIRECTOR_AGENT_ID": "squad-builder-g1-0", "DIRECTOR_TEAM": "squad",
		"DIRECTOR_WORKSPACE": "acme", "DIRECTOR_NATS_USER": "squad", "NATS_URL": "nats://127.0.0.1:4222",
		"PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	if env["HOME"] == "" {
		t.Error("the command got no HOME")
	}
	for _, k := range []string{"DAEMON_ONLY_MARKER", "MARVEL_SOCKET", "MARVEL_HEARTBEAT_TOKEN", "DIRECTOR_NATS_PASS"} {
		if v, ok := env[k]; ok {
			t.Errorf("the command got %s = %q", k, v)
		}
	}
}

// From the recipe and the role a command gets only the names listed for it. A
// name that was not passed is named in a refusal, never its value.
func TestPreflightUnlistedEnvNameIsNotPassedAndIsNamed(t *testing.T) {
	f := preflightFixture(t, "exit 1", loadedStartLimit)
	rerecipe(t, f.host.libHost, recipeWith(t, "[env]\n", "[env]\nDIRECTOR_ROLE = \"builder\"\n")+preflightTable("tool:check", loadedStartLimit))
	// A name that says it holds a secret is not passed, listed or not.
	// A name that only looks like one of those words still passes.
	plain := []string{"MONKEY_MODE", "PASSIVE_MODE", "KEYBOARD", "PASSAGE"}
	f.host.checks[0].Env = append([]string{"DIRECTOR_ROLE", "GITHUB_TOKEN"}, plain...)
	editBuilder(t, f.mgr, func(r *api.Role) {
		r.Runtime.Env = map[string]string{"GITHUB_TOKEN": scopeValue}
		for _, n := range plain {
			r.Runtime.Env[n] = "on"
		}
	})
	err := tried(t, f.mgr)
	wantRefused(t, err, "SEAT_SCOPE", "GITHUB_TOKEN")
	env := f.env(t)
	if _, ok := env["GITHUB_TOKEN"]; ok {
		t.Error("a listed secret name was passed: GITHUB_TOKEN")
	}
	for _, n := range plain {
		if env[n] != "on" {
			t.Errorf("a listed plain name was not passed: %s = %q", n, env[n])
		}
	}
	if env["DIRECTOR_ROLE"] != "builder" {
		t.Errorf("a listed name was not passed: DIRECTOR_ROLE = %q", env["DIRECTOR_ROLE"])
	}
	if _, ok := env["SEAT_SCOPE"]; ok {
		t.Error("an unlisted name was passed: SEAT_SCOPE")
	}
	if strings.Contains(err.Error(), scopeValue) {
		t.Errorf("the refusal quotes a value: %v", err)
	}
}

// A list that would let a library load code or move a lookup is refused whole.
func TestPreflightListedLoaderNameRefusesTheList(t *testing.T) {
	for _, name := range []string{"DYLD_INSERT_LIBRARIES", "LD_PRELOAD", "PATH", "HOME", "BASH_ENV", "ENV"} {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, "exit 0", loadedStartLimit)
			f.host.checks = append(f.host.checks, config.AllowedCheck{Path: "/opt/acme/bin/other", Env: []string{name}})
			wantRefused(t, tried(t, f.mgr), "allowed checks", name)
			f.notRun(t)
		})
	}
}

// No secret value reaches a command, also when the host lists its name.
func TestPreflightSecretNeverReachesTheCommand(t *testing.T) {
	const marker = "secret-marker-7d2"
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	f.mgr.Bus = preBus{}
	f.mgr.SocketPath = "/tmp/marvel-preflight.sock"
	names := []string{
		"DIRECTOR_NATS_PASS", "DIRECTOR_NATS_CREDS", "MARVEL_HEARTBEAT_TOKEN",
		"GITHUB_TOKEN", "DB_PASSWORD", "ACME_PASSWD", "api_secret", "Aws_Credentials", "DEPLOY_KEY", "smtp_pass", "Token",
	}
	f.host.checks[0].Env = names
	editBuilder(t, f.mgr, func(r *api.Role) {
		r.Runtime.Env = map[string]string{}
		for _, n := range names {
			r.Runtime.Env[n] = marker
		}
	})
	mustStart(t, tried(t, f.mgr))
	all := f.read(t, "env")
	for _, secret := range []string{marker, "team-pw", "url-secret-5a"} {
		if strings.Contains(all, secret) {
			t.Errorf("the command's environment holds a secret value (%s):\n%s", secret, all)
		}
	}
}

// Exit 75 says "unreachable, try again"; any other failure holds the role.
func TestPreflightExit75IsRetriedAndOtherExitsHold(t *testing.T) {
	for code, holds := range map[int]int{1: 1, 2: 1, 75: 0} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f := preflightFixture(t, fmt.Sprintf("exit %d", code), loadedStartLimit)
			wantRefused(t, tried(t, f.mgr), fmt.Sprintf("exited %d", code))
			if got := len(f.mgr.LibraryHolds()); got != holds {
				t.Errorf("exit %d left %d holds, want %d", code, got, holds)
			}
		})
	}
}

// childPID waits for the pid the stub wrote of a program it started.
func (f *preFixture) childPID(t *testing.T) int {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(f.out, "child"))
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && perr == nil && pid > 1 {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pre-flight command did not start its child: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func wantGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			t.Fatalf("a program the check started is still running (pid %d)", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waits is a stub that starts a program and waits for it, as a check waiting
// for a hub does.
func (f *preFixture) waits(t *testing.T) {
	t.Helper()
	writeStub(t, f.stub, f.out, fmt.Sprintf("/bin/sleep 30 &\necho $! > '%s/child'\nwait", f.out))
}

// At the limit the whole group is ended, the failure is retried, and the
// killed check does not count as a stuck one.
func TestPreflightTimeLimitKillsTheGroupAndIsRetried(t *testing.T) {
	f := preflightFixture(t, "exit 0", "6s")
	f.waits(t)
	wantRefused(t, tried(t, f.mgr), "timed out")
	wantGone(t, f.childPID(t))
	if got := len(f.mgr.LibraryHolds()); got != 0 {
		t.Errorf("a time limit held the role at once: %d holds", got)
	}
	f.mgr.libraryMu.Lock()
	stale := f.mgr.libraryStale["acme/squad/builder"]
	f.mgr.libraryMu.Unlock()
	if stale != 0 {
		t.Errorf("a killed check counts as stuck: %d", stale)
	}
}

// A program the leader leaves in its group dies with the group.
func TestPreflightEndsWhatTheCommandLeavesBehind(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	writeStub(t, f.stub, f.out, fmt.Sprintf("/bin/sleep 120 &\necho $! > '%s/child'\nexit 0", f.out))
	mustStart(t, tried(t, f.mgr))
	wantGone(t, f.childPID(t))
}

// A recipe's limit may be longer than the minute a check of the libraries alone
// is given.
func TestPreflightMayRunLongerThanTheLibraryCheckLimit(t *testing.T) {
	f := preflightFixture(t, "exit 0", "5m")
	clk := &struct {
		base  time.Time
		ahead chan time.Duration
	}{time.Now(), make(chan time.Duration, 1)}
	clk.ahead <- 0
	f.mgr.Clock = func() time.Time {
		d := <-clk.ahead
		clk.ahead <- d
		return clk.base.Add(d)
	}
	gate := filepath.Join(f.out, "gate")
	writeStub(t, f.stub, f.out, fmt.Sprintf("i=0\nwhile [ ! -f '%s' ] && [ $i -lt 500 ]; do /bin/sleep 0.02; i=$((i+1)); done", gate))
	_ = f.mgr.Create(builderSession())
	deadline := time.Now().Add(45 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(f.out, "args")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pre-flight command did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	<-clk.ahead
	clk.ahead <- 2 * time.Minute
	if err := f.mgr.Create(builderSession()); err == nil || !strings.Contains(err.Error(), checking) {
		t.Errorf("a check inside its limit reads as %v", err)
	}
	libWrite(t, gate, "go\n")
	mustStart(t, tried(t, f.mgr))
}

// Stopping ends a running check, so none outlives its time limit.
func TestPreflightStopChecksEndsARunningCheck(t *testing.T) {
	f := preflightFixture(t, "exit 0", "1m")
	f.waits(t)
	_ = f.mgr.Create(builderSession())
	pid := f.childPID(t)
	f.mgr.StopChecks()
	wantGone(t, pid)
	if got := len(f.mgr.LibraryHolds()); got != 0 {
		t.Errorf("a check ended by a stop held the role: %d holds", got)
	}
}

// A refusal names the command as the recipe writes it: an expanded value is in
// no event, hold or log.
func TestPreflightArgumentValuesStayOutOfEventsHoldsAndLogs(t *testing.T) {
	logs := captureLog(t)
	f := preflightFixture(t, "echo \"$2\"; echo \"$2\" >&2; exit 1", loadedStartLimit)
	err := tried(t, f.mgr)
	wantRefused(t, err, f.stub, "{param:scope}", "exited 1")
	if got := f.read(t, "args"); !strings.Contains(got, scopeValue) {
		t.Fatalf("the command did not get the value: %q", got)
	}
	seen := []string{err.Error(), logs.String()}
	for _, h := range f.mgr.LibraryHolds() {
		seen = append(seen, h.Reason)
	}
	for _, e := range f.mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 32) {
		seen = append(seen, fmt.Sprintf("%+v", e))
	}
	for _, s := range seen {
		if strings.Contains(s, scopeValue) {
			t.Errorf("an argument's value was kept: %s", s)
		}
	}
}

// The host's ceiling bounds a recipe's limit.
func TestPreflightTimeoutOverTheHostCeilingIsRefused(t *testing.T) {
	f := preflightFixture(t, "exit 0", "2m")
	f.host.max = time.Minute
	wantRefused(t, tried(t, f.mgr), "over the ceiling")
	f.notRun(t)
}

// A pass answers for the session that asked: another name does not take it.
func TestPreflightPassBelongsToTheSessionThatAsked(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	_ = f.mgr.Create(builderSession())
	checkEnded(t, f.mgr)
	other := builderSession()
	other.Name = "squad-builder-g1-1"
	if err := f.mgr.Create(other); err == nil || !strings.Contains(err.Error(), checking) {
		t.Errorf("another session took the pass: %v", err)
	}
	mustStart(t, f.mgr.Create(builderSession()))
	if got := f.env(t)["MARVEL_SESSION"]; got != "squad-builder-g1-0" {
		t.Errorf("the check ran for %q", got)
	}
}

// A role held by a marvel that ran no pre-flight is checked again by this one.
func TestPreflightChangesTheInputsOfARoleWithARecipe(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	_, inputs, _, err := f.mgr.libraryRequestFor(builderSession())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inputs, "checks-v1") {
		t.Errorf("the inputs of a role with a recipe do not name checks-v1: %s", inputs)
	}
}
