package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// doctorRunTimeout bounds every program doctor runs. A status command that
// hangs must not hang doctor. doctorWaitDelay is how long the output is read
// after the program ends. Both are variables so a test can set them.
var (
	doctorRunTimeout = 10 * time.Second
	doctorWaitDelay  = time.Second
)

// doctorLimit makes the context that bounds one program. A test replaces it to
// say when the limit passes.
var doctorLimit = func() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), doctorRunTimeout)
}

var (
	errDoctorTimeout     = errors.New("timed out")
	errDoctorInterrupted = errors.New("interrupted")
)

// runBounded runs a program and returns its combined output. The program gets
// its own process group, so a timeout takes its children with it, and
// WaitDelay closes the pipes if one still holds them. A program that had exited
// and been waited for when the limit passed is read by its exit, never called a
// timeout. One not yet waited for then is a timeout whatever it goes on to print
// or exit with: the group kill does not reach every member at once, so a program
// whose child dies first can still answer and exit 0. A command ending right at
// the limit can so read as unknown, never as a false PASS.
//
// A program in its own group does not get the terminal's interrupt, so an
// interrupt or a termination sent to doctor kills the group and is then raised
// again on doctor.
func runBounded(name string, args ...string) (string, error) {
	sigs := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		// A signal doctor was started ignoring stays ignored.
		if !signal.Ignored(sig) {
			signal.Notify(sigs, sig)
		}
	}
	defer signal.Stop(sigs)
	ctx, cancel := doctorLimit()
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Set by Cancel, which has returned by the time CombinedOutput does.
	overran := false
	cmd.Cancel = func() error {
		err := cancelGroup(cmd.Process)
		overran = !errors.Is(err, os.ErrProcessDone)
		return err
	}
	cmd.WaitDelay = doctorWaitDelay

	var caught os.Signal
	done, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case caught = <-sigs:
			cancel()
		case <-done:
		}
	}()
	out, err := cmd.CombinedOutput()
	close(done)
	<-watched
	if caught == nil {
		select {
		case caught = <-sigs:
		default:
		}
	}
	if sig, ok := caught.(syscall.Signal); ok {
		signal.Stop(sigs)
		_ = syscall.Kill(os.Getpid(), sig)
		// Give the signal time to end doctor before it runs anything else.
		time.Sleep(time.Second)
		return string(out), errDoctorInterrupted
	}

	state := cmd.ProcessState
	exited := state != nil && state.Exited()
	switch {
	case overran:
		return string(out), errDoctorTimeout
	case exited && state.Success():
		return string(out), nil
	}
	return string(out), err
}

// cancelGroup kills the child's process group, unless the child has already
// been waited for: its pid may then belong to someone else.
func cancelGroup(p *os.Process) error {
	if err := p.Signal(syscall.Signal(0)); err != nil {
		return os.ErrProcessDone
	}
	return doctorKillGroup(p.Pid)
}

// doctorKillGroup kills the process group led by pid. A test replaces it to
// force the order in which the group's members die.
var doctorKillGroup = func(pid int) error { return syscall.Kill(-pid, syscall.SIGKILL) }

const loginNotFound = "unknown: not found on PATH, so its login was not asked"

type loginState int

const (
	loginUnknown loginState = iota
	loginIn
	loginOut
)

// harnessLogin is a harness's own read-only status command and how to read its
// answer. read gets the output and whether the command exited 0. An answer it
// does not recognize is loginUnknown, never loginIn. The output can name an
// account, so none of it is ever printed. loginIn means a login is saved: none
// of these commands is known to test it with the vendor.
type harnessLogin struct {
	args  []string
	login string
	read  func(out string, ok bool) loginState
	// notRun says why doctor runs nothing for this harness.
	notRun string
}

var (
	codexLoggedIn     = regexp.MustCompile(`(?m)^(Logged in using |API key configured)`)
	codexLoggedOut    = regexp.MustCompile(`(?m)^Not logged in`)
	freehandSaved     = regexp.MustCompile(`(?m)^(Signed in with ChatGPT|API key \S+: saved)`)
	freehandSignedOut = regexp.MustCompile(`(?m)^Not signed in with ChatGPT`)
	freehandNoKeys    = regexp.MustCompile(`(?m)^No API keys`)
)

// harnessLogins maps a harness program to its status command. doctor asks only
// that command and never reads a credential file. A harness absent from the map
// has no status command doctor knows, and reads as skipped.
var harnessLogins = map[string]harnessLogin{
	"claude": {args: []string{"auth", "status"}, login: "claude auth login", read: func(out string, ok bool) loginState {
		// The whole answer must be the JSON object: a fragment inside other
		// text is not an answer.
		var st struct {
			LoggedIn *bool `json:"loggedIn"`
		}
		switch {
		case json.Unmarshal([]byte(strings.TrimSpace(out)), &st) != nil || st.LoggedIn == nil:
			return loginUnknown
		case !*st.LoggedIn:
			return loginOut
		case ok:
			return loginIn
		}
		return loginUnknown
	}},
	"codex": {args: []string{"login", "status"}, login: "codex login", read: func(out string, ok bool) loginState {
		switch {
		case ok && codexLoggedIn.MatchString(out):
			return loginIn
		case !ok && codexLoggedOut.MatchString(out):
			return loginOut
		}
		return loginUnknown
	}},
	// opencode creates its directories on every run, and doctor writes
	// nothing.
	"opencode": {notRun: "unknown: not checked, since its status command writes to disk"},
	// A key in doctor's own environment, or Copilot alone, says nothing about a
	// seat's login, so only a saved one counts.
	"freehand": {args: []string{"status"}, login: "freehand login", read: func(out string, ok bool) loginState {
		switch {
		case ok && freehandSaved.MatchString(out):
			return loginIn
		case !ok && freehandSignedOut.MatchString(out) && freehandNoKeys.MatchString(out):
			return loginOut
		}
		return loginUnknown
	}},
}

// askLogin runs one status command and writes its line.
func askLogin(r *doctorReport, in doctorInput, base, prog string, h harnessLogin) {
	name := "login " + base
	out, err := in.Run(prog, h.args...)
	switch {
	case errors.Is(err, errDoctorTimeout):
		r.line(statWarn, name, "unknown: the status command did not answer within "+doctorRunTimeout.String(), "")
		return
	case errors.Is(err, fs.ErrNotExist):
		r.line(statSkip, name, loginNotFound, "")
		return
	}
	switch h.read(out, err == nil) {
	case loginIn:
		r.line(statPass, name, "login saved, not checked with the vendor", "")
	case loginOut:
		r.line(statFail, name, "not logged in", "log in with `"+h.login+"`")
	default:
		r.line(statWarn, name, "unknown: the status command failed, or its answer was not understood", "")
	}
}
