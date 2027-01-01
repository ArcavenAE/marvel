package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

func (f *preFixture) wantHolds(t *testing.T, want int) {
	t.Helper()
	checkEnded(t, f.mgr)
	if got := len(f.mgr.LibraryHolds()); got != want {
		t.Errorf("%d holds, want %d", got, want)
	}
}

// Links are followed, so the folders of the link and of its target both count.
func TestPreflightUnsafeFolderOrFileIsRefused(t *testing.T) {
	open := func(t *testing.T) string {
		d := t.TempDir()
		if err := os.Chmod(d, 0o777); err != nil {
			t.Fatal(err)
		}
		return d
	}
	link := func(t *testing.T, f *preFixture, target, dir string) {
		l := filepath.Join(dir, "check-link")
		if err := os.Symlink(target, l); err != nil {
			t.Fatal(err)
		}
		f.host.tools["check"], f.host.checks[0].Path = l, l
	}
	for name, breakIt := range map[string]func(t *testing.T, f *preFixture){
		"the link's folder": func(t *testing.T, f *preFixture) { link(t, f, f.stub, open(t)) },
		"the target's folder": func(t *testing.T, f *preFixture) {
			target := filepath.Join(open(t), "check")
			writeStub(t, target, f.out, "exit 0")
			link(t, f, target, t.TempDir())
		},
		"a folder higher up": func(t *testing.T, f *preFixture) {
			d := filepath.Join(open(t), "bin")
			libWrite(t, filepath.Join(d, "x"), "")
			p := filepath.Join(d, "check")
			writeStub(t, p, f.out, "exit 0")
			f.host.tools["check"], f.host.checks[0].Path = p, p
		},
		"not executable": func(t *testing.T, f *preFixture) {
			if err := os.Chmod(f.stub, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a directory": func(t *testing.T, f *preFixture) {
			d := t.TempDir()
			f.host.tools["check"], f.host.checks[0].Path = d, d
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, "exit 0", loadedStartLimit)
			breakIt(t, f)
			wantRefused(t, tried(t, f.mgr))
			f.notRun(t)
			f.wantHolds(t, 1)
		})
	}
}

// The path is compared byte for byte: another spelling of it, or a link to a
// listed program, is not listed.
func TestPreflightPathIsComparedByteForByte(t *testing.T) {
	for name, spell := range map[string]func(t *testing.T, p string) string{
		"dot": func(_ *testing.T, p string) string { return filepath.Dir(p) + "/./" + filepath.Base(p) },
		"link": func(t *testing.T, p string) string {
			l := filepath.Join(t.TempDir(), "check")
			if err := os.Symlink(p, l); err != nil {
				t.Fatal(err)
			}
			return l
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, "exit 0", loadedStartLimit)
			f.host.tools["check"] = spell(t, f.stub)
			wantRefused(t, tried(t, f.mgr), "allowed checks")
			f.notRun(t)
		})
	}
}

// A library that is not accepted never gets its command run.
func TestPreflightOfAnUnacceptedLibraryIsNotRun(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	f.host.accepted = f.host.accepted[:1]
	wantRefused(t, tried(t, f.mgr), "is not on the accepted list")
	f.notRun(t)
}

// badHost cannot read its checks.
type badHost struct{ *checkHost }

func (h badHost) Checks() ([]config.AllowedCheck, time.Duration, error) {
	return h.checks, h.max, errors.New("the ceiling is not a duration")
}

func TestPreflightUnreadableHostListRefusesEveryCommand(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	f.mgr.Libraries = badHost{f.host}
	wantRefused(t, tried(t, f.mgr))
	f.notRun(t)
}

// A recipe that names no limit gets the host's ceiling when that is under 30s.
func TestPreflightDefaultLimitIsUnderTheCeiling(t *testing.T) {
	f := preflightFixture(t, "exec /bin/sleep 30", "")
	f.host.max = time.Second
	wantRefused(t, tried(t, f.mgr), "timed out")
	f.wantHolds(t, 0)
}

// Only the exit code 75, a foreign signal and a failed start are retried.
func TestPreflightWhatIsHeldAndWhatIsRetried(t *testing.T) {
	for name, c := range map[string]struct {
		body  string
		holds int
	}{
		"exit 175": {"exit 175", 1}, "says 75, exits 1": {"echo 75 >&2; exit 1", 1},
		"a signal": {"kill -TERM $$; /bin/sleep 5", 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, c.body, loadedStartLimit)
			wantRefused(t, tried(t, f.mgr))
			f.read(t, "args")
			f.wantHolds(t, c.holds)
		})
	}
	t.Run("a failed start", func(t *testing.T) {
		f := preflightFixture(t, "exit 0", loadedStartLimit)
		if err := os.WriteFile(f.stub, []byte("#!/nonexistent/interpreter\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, tried(t, f.mgr))
		f.wantHolds(t, 0)
	})
}

// The command starts in / with nothing to read, and what it prints goes nowhere.
func TestPreflightRunsInRootWithNoInputOrOutput(t *testing.T) {
	file := func(body string) *os.File {
		p := filepath.Join(t.TempDir(), "f")
		libWrite(t, p, body)
		fh, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fh.Close() })
		return fh
	}
	in, out := file("daemon input\n"), file("")
	oldIn, oldOut, oldErr := os.Stdin, os.Stdout, os.Stderr
	t.Cleanup(func() { os.Stdin, os.Stdout, os.Stderr = oldIn, oldOut, oldErr })
	logs := captureLog(t)
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	writeStub(t, f.stub, f.out, fmt.Sprintf("/bin/pwd > '%s/pwd'\n/bin/cat > '%s/stdin'\necho said-7c; echo said-7c >&2", f.out, f.out))
	os.Stdin, os.Stdout, os.Stderr = in, out, out
	err := tried(t, f.mgr)
	os.Stdin, os.Stdout, os.Stderr = oldIn, oldOut, oldErr
	mustStart(t, err)
	if got := strings.TrimSpace(f.read(t, "pwd")); got != "/" {
		t.Errorf("the command ran in %q", got)
	}
	if got := f.read(t, "stdin"); got != "" {
		t.Errorf("the command read %q", got)
	}
	data, rerr := os.ReadFile(out.Name())
	if rerr != nil {
		t.Fatal(rerr)
	}
	if strings.Contains(string(data)+logs.String(), "said-7c") {
		t.Error("the command's output was kept")
	}
}

// Marvel's own values win over a role's, also when the host lists the name.
func TestPreflightMarvelsValuesWin(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	f.mgr.Bus = preBus{}
	f.host.checks[0].Env = []string{"DIRECTOR_TEAM", "DIRECTOR_NATS_USER"}
	editBuilder(t, f.mgr, func(r *api.Role) {
		r.Runtime.Env = map[string]string{"DIRECTOR_TEAM": "other", "DIRECTOR_NATS_USER": "other"}
	})
	mustStart(t, tried(t, f.mgr))
	for _, k := range []string{"DIRECTOR_TEAM", "DIRECTOR_NATS_USER"} {
		if got := f.env(t)[k]; got != "squad" {
			t.Errorf("%s = %q, want squad", k, got)
		}
	}
}

func TestPreflightEveryLoaderNameRefusesTheList(t *testing.T) {
	for _, name := range []string{
		"DYLD_LIBRARY_PATH", "LD_LIBRARY_PATH", "SHELL", "IFS", "CDPATH", "SHELLOPTS", "BASHOPTS", "ZDOTDIR", "TMPDIR",
		"PYTHONPATH", "PERL5LIB", "RUBYOPT", "NODE_OPTIONS", "GIT_SSH_COMMAND", "XDG_CONFIG_HOME",
	} {
		t.Run(name, func(t *testing.T) {
			f := preflightFixture(t, "exit 0", loadedStartLimit)
			f.host.checks[0].Env = []string{name}
			wantRefused(t, tried(t, f.mgr), "allowed checks", name)
			f.notRun(t)
		})
	}
}

// A pass its session never takes does not keep another from its own check.
func TestPreflightAnUntakenPassGivesWay(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	base := time.Now()
	var ahead atomic.Int64
	f.mgr.Clock = func() time.Time { return base.Add(time.Duration(ahead.Load())) }
	_ = f.mgr.Create(builderSession())
	checkEnded(t, f.mgr)
	ahead.Store(int64(libraryPassFresh + time.Second))
	deadline := time.Now().Add(45 * time.Second)
	for {
		other := builderSession()
		other.Name = "squad-builder-g1-1"
		err := f.mgr.Create(other)
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
			t.Fatalf("the other session was not started: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.env(t)["MARVEL_SESSION"]; got != "squad-builder-g1-1" {
		t.Errorf("the check ran for %q", got)
	}
}

// A check ended by a stop is not held once it has answered, and none starts
// after the stop.
func TestPreflightStopChecksLeavesNoHoldAndStartsNoOther(t *testing.T) {
	f := preflightFixture(t, "exit 0", "1m")
	f.waits(t)
	_ = f.mgr.Create(builderSession())
	pid := f.childPID(t)
	f.mgr.StopChecks()
	wantGone(t, pid)
	f.wantHolds(t, 0)
	f.mgr.libraryMu.Lock()
	counted := !f.mgr.libraryChecks["acme/squad/builder"].firstFail.IsZero()
	f.mgr.libraryMu.Unlock()
	if counted {
		t.Error("a check ended by a stop counts as a failure")
	}

	g := preflightFixture(t, "exit 0", loadedStartLimit)
	g.mgr.StopChecks()
	_ = g.mgr.Create(builderSession())
	checkEnded(t, g.mgr)
	g.notRun(t)
	g.wantHolds(t, 0)
}

// A program that left the group is not waited for.
func TestPreflightDoesNotWaitForAProgramThatLeftTheGroup(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	writeStub(t, f.stub, f.out, fmt.Sprintf(
		"/usr/bin/perl -e 'setpgrp(0,0); open(F,\">\",$ARGV[0]); print F $$; close(F); sleep 120' '%s/child' &\nwhile [ ! -s '%s/child' ]; do /bin/sleep 0.02; done\nexit 0", f.out, f.out))
	mustStart(t, tried(t, f.mgr))
	if err := syscall.Kill(f.childPID(t), 0); err != nil {
		t.Errorf("the program outside the group is gone: %v", err)
	}
}
